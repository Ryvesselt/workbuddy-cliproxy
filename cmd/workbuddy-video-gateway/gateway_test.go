package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGatewayVideoLifecycle(t *testing.T) {
	const download = "https://video.example/output.mp4?token=abc&expires=123"
	var submitted, queried atomic.Int32
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer manager-key" || r.Header.Get("X-API-Key") != "" {
			t.Error("gateway did not separate the backend management credential")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET " + cpaVideoPrefix + "/models":
			fmt.Fprint(w, `{"data":[{"id":"minimax-video-h3"}],"auth_index":"account-a"}`)
		case "POST " + cpaVideoPrefix + "/generations":
			submitted.Add(1)
			if r.URL.Query().Get("auth_index") != "account-a" || r.URL.Query().Has("key") {
				t.Errorf("unexpected backend query: %v", r.URL.Query())
			}
			body, _ := io.ReadAll(r.Body)
			if string(body) != `{"model":"minimax-video-h3","prompt":"tea","seconds":4}` {
				t.Errorf("video request changed: %s", body)
			}
			w.WriteHeader(http.StatusAccepted)
			fmt.Fprint(w, `{"id":"upstream-123","auth_index":"account-a","status":"queued"}`)
		case "GET " + cpaVideoPrefix + "/tasks":
			queried.Add(1)
			if r.URL.Query().Get("task_id") != "upstream-123" || r.URL.Query().Get("auth_index") != "account-a" {
				t.Errorf("gateway did not route to the original task and credential: %v", r.URL.Query())
			}
			fmt.Fprintf(w, `{"id":"upstream-123","status":"completed","credit":71.43,"videos":[{"url":%q}]}`, download)
		default:
			t.Errorf("unexpected backend route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cpa.Close()
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("api-keys: [client-a, client-b]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cpaURL, _ := url.Parse(cpa.URL)
	gateway := (&videoGateway{cpaURL: cpaURL, configPath: config, managementKey: "manager-key", client: cpa.Client()}).routes()
	request := func(method, path, header, value, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if header != "" {
			req.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		gateway.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: HTTP %d, want %d (%s)", method, path, rec.Code, want, rec.Body)
		}
		return rec
	}
	models := publicVideoPrefix + "/models"
	request("GET", models, "", "", "", http.StatusUnauthorized)
	request("GET", models, "Authorization", "Bearer manager-key", "", http.StatusUnauthorized)
	request("GET", cpaVideoPrefix+"/models", "Authorization", "Bearer client-a", "", http.StatusNotFound)
	request("GET", models, "X-API-Key", "client-b", "", http.StatusOK)
	request("POST", publicVideoPrefix+"/generations", "Authorization", "Bearer client-a",
		strings.Repeat("x", maxVideoJSON+1), http.StatusRequestEntityTooLarge)

	payload := `{"model":"minimax-video-h3","prompt":"tea","seconds":4}`
	response := request("POST", publicVideoPrefix+"?auth_index=account-a&key=ignored", "Authorization", "Bearer client-a", payload, http.StatusAccepted)
	var ref videoTaskRef
	if err := json.Unmarshal(response.Body.Bytes(), &ref); err != nil ||
		ref.ID == "" || ref.ID == "upstream-123" || ref.AuthIndex != "account-a" {
		t.Fatalf("invalid public task: %s", response.Body)
	}
	poll := publicVideoPrefix + "/tasks?task_id=" + url.QueryEscape(ref.ID)
	request("GET", poll, "Authorization", "Bearer client-b", "", http.StatusNotFound)
	request("GET", poll+"&auth_index=account-b", "Authorization", "Bearer client-a", "", http.StatusNotFound)
	request("GET", publicVideoPrefix+"/tasks?task_id=upstream-123", "Authorization", "Bearer client-a", "", http.StatusNotFound)
	request("GET", poll+"Z", "Authorization", "Bearer client-a", "", http.StatusNotFound)
	response = request("GET", poll, "Authorization", "Bearer client-a", "", http.StatusOK)
	var task struct {
		ID, Status string
		Credit     float64
		Videos     []struct{ URL string }
	}
	if err := json.Unmarshal(response.Body.Bytes(), &task); err != nil || task.ID != ref.ID ||
		task.Status != "completed" || task.Credit != 71.43 || len(task.Videos) != 1 || task.Videos[0].URL != download {
		t.Fatalf("invalid public response: %s", response.Body)
	}
	if submitted.Load() != 1 || queried.Load() != 1 {
		t.Fatalf("unexpected calls upstream: submitted=%d queried=%d", submitted.Load(), queried.Load())
	}
	if err := os.WriteFile(config, []byte("api-keys: [client-a]\naccess: {api-keys: []}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	request("GET", models, "Authorization", "Bearer client-a", "", http.StatusUnauthorized)
}

func TestGatewayCPAKeyLayouts(t *testing.T) {
	tests := []struct {
		name, yaml string
		want       []string
		invalid    bool
	}{
		{"legacy", "api-keys: [client-a, client-b]\n", []string{"client-a", "client-b"}, false},
		{"current", "access: {api-keys: [client-b]}\napi-keys: [client-a]\n", []string{"client-b"}, false},
		{"provider map", "api-keys: {codex: [{api-key: upstream}]}\n", nil, false},
		{"no keys", "port: 8317\n", nil, false},
		{"invalid", "access: {api-keys: bad}\napi-keys: [client-a]\n", nil, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(p, []byte(test.yaml), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := loadAPIKeys(p)
			if (err != nil) != test.invalid || strings.Join(got, ",") != strings.Join(test.want, ",") {
				t.Fatalf("keys=%v, err=%v, want %v", got, err, test.want)
			}
		})
	}
}

func TestGatewayDoesNotFollowBackendRedirect(t *testing.T) {
	var redirected atomic.Bool
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		redirected.Store(true)
	}))
	defer destination.Close()
	cpa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer cpa.Close()
	config := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(config, []byte("api-keys: [client]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	base, _ := url.Parse(cpa.URL)
	client := cpa.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	gateway := (&videoGateway{cpaURL: base, configPath: config, managementKey: "hidden-key", client: client}).routes()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", publicVideoPrefix+"/models", nil)
	req.Header.Set("Authorization", "Bearer client")
	gateway.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway || redirected.Load() || rec.Header().Get("Location") != "" ||
		bytes.Contains(rec.Body.Bytes(), []byte("hidden-key")) {
		t.Fatalf("unsafe redirect response: HTTP %d %s", rec.Code, rec.Body)
	}
}
