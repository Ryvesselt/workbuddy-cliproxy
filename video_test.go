package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

func TestVideoRegistration(t *testing.T) {
	for _, version := range []uint32{1, 5, 6, 10} {
		r := wbRegistration(version)
		if enabled := version >= 6; r.Capabilities.ManagementAPI != enabled ||
			(r.SchemaVersion >= 6) != enabled || !r.Capabilities.Executor {
			t.Fatalf("host schema %d: %#v", version, r)
		}
	}
}

func TestVideoManagementLifecycle(t *testing.T) {
	const signedURL = "https://media.example/result.mp4?token=abc&expires=123"
	var submitted int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer selected-token" ||
			req.Header.Get("X-Refresh-Token") != "" {
			t.Errorf("incorrect credential headers for %s", req.URL.Path)
		}
		switch req.URL.Path {
		case "/v3/config":
			fmt.Fprint(w, `{"code":0,"data":{"models":[{"id":"chat","tags":[]},{"id":"video","name":"Video","tags":["text-to-video","image-to-video"],"videoGeneration":{"defaultSeconds":5}},{"id":"disabled-video","enabled":false,"tags":["text-to-video"]}]}}`)
		case "/v2/videos/generations":
			submitted++
			var body struct {
				Model        string
				Seconds      int
				Watermark    bool
				ImageURL     string `json:"image_url"`
				ReferenceURL []struct {
					VideoURL string `json:"video_url"`
				} `json:"reference_videos"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != "video" ||
				body.Seconds != 5 || !body.Watermark || body.ImageURL != "https://media.example/frame.png" ||
				len(body.ReferenceURL) != 1 || body.ReferenceURL[0].VideoURL != "https://media.example/reference.mp4" {
				t.Errorf("bad forwarded payload: %#v, %v", body, err)
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"code":0,"data":{"id":"task-123"}}`)
		case "/v2/videos/tasks":
			var body map[string]string
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil || req.Method != http.MethodPost || body["task_id"] != "task-123" {
				t.Errorf("bad upstream poll: %s %v %v", req.Method, body, err)
			}
			fmt.Fprintf(w, `{"code":0,"data":{"status":"completed","data":[{"url":%q}],"usage":{"credit":71.43}}}`, signedURL)
		default:
			t.Errorf("unexpected upstream path %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	call := func(method string, request []byte) ([]byte, error) {
		switch method {
		case pluginabi.MethodHostAuthList:
			return []byte(`{"ok":true,"result":{"files":[{"provider":"workbuddy","auth_index":"first"},{"provider":"workbuddy","auth_index":"selected"},{"provider":"xai","auth_index":"other"},{"provider":"workbuddy","auth_index":"disabled","disabled":true}]}}`), nil
		case pluginabi.MethodHostAuthGet:
			var credential pluginapi.HostAuthGetRequest
			if err := json.Unmarshal(request, &credential); err != nil || credential.AuthIndex != "selected" {
				t.Fatalf("selected the wrong credential: %s", request)
			}
			return []byte(`{"ok":true,"result":{"json":{"auth":{"accessToken":"selected-token","refreshToken":"refresh-token"}}}}`), nil
		}
		t.Fatalf("unexpected callback %s", method)
		return nil, nil
	}
	request := pluginapi.ManagementRequest{
		Method: http.MethodGet, Path: "/v0/management" + videoModelsRoute,
		Query: url.Values{},
	}
	serve := func(wantStatus int, wantBody string) {
		t.Helper()
		resp := serveVideo(request, call, upstream.Client(), upstream.URL)
		if resp.StatusCode != wantStatus || !strings.Contains(string(resp.Body), wantBody) {
			t.Fatalf("got %d %s, want %d containing %q", resp.StatusCode, resp.Body, wantStatus, wantBody)
		}
	}
	serve(http.StatusBadRequest, "multiple WorkBuddy credentials")
	request.Query.Set("auth_index", "disabled")
	serve(http.StatusNotFound, "no matching enabled WorkBuddy credential")
	request.Query.Set("auth_index", "selected")
	serve(http.StatusOK, `"id":"video"`)
	request.Method, request.Path = http.MethodPost, "/v0/management"+videoGenerateRoute
	request.Body = []byte(`{"model":"video","prompt":"A teacup","seconds":0}`)
	serve(http.StatusBadRequest, "positive integer")
	request.Body = []byte(`{"model":"video","prompt":"A teacup","watermark":false,"image_url":"https://media.example/frame.png","reference_videos":[{"video_url":"https://media.example/reference.mp4"}]}`)
	serve(http.StatusAccepted, `"id":"task-123"`)
	if submitted != 1 {
		t.Fatalf("submitted %d jobs, want one", submitted)
	}
	request.Method, request.Path = http.MethodGet, "/v0/management"+videoTaskRoute
	request.Body = nil
	request.Query.Set("task_id", "task-123")
	response := serveVideo(request, call, upstream.Client(), upstream.URL)
	var task videoTask
	if err := json.Unmarshal(response.Body, &task); err != nil || response.StatusCode != http.StatusOK ||
		task.ID != "task-123" || task.Status != "completed" || task.Credit == nil || *task.Credit != 71.43 ||
		len(task.Videos) != 1 || task.Videos[0].URL != signedURL {
		t.Fatalf("unexpected task response: %d %s", response.StatusCode, response.Body)
	}
}

func TestVideoModelsStayOutOfChatCatalog(t *testing.T) {
	raw := []byte(`{"data":{"models":[{"id":"chat-model","tags":["chat"]},{"id":"kling-video-v3","tags":["text-to-video"]},{"id":"other-video","videoGeneration":{}}]}}`)
	models := parseModelCatalog(raw)
	if len(models) != 1 || models[0].ID != "chat-model" {
		t.Fatalf("unexpected chat catalog: %#v", models)
	}
}
