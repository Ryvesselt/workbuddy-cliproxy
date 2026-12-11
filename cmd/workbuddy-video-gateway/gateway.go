package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
)

const (
	publicVideoPrefix = "/v1/workbuddy/videos"
	cpaVideoPrefix    = "/v0/management/workbuddy/videos"
	maxVideoJSON      = 4 << 20
)

type videoGateway struct {
	cpaURL        *url.URL
	configPath    string
	managementKey string
	client        *http.Client
}

func (g *videoGateway) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+publicVideoPrefix+"/models", g.handle("models"))
	mux.HandleFunc("POST "+publicVideoPrefix, g.handle("generations"))
	mux.HandleFunc("POST "+publicVideoPrefix+"/generations", g.handle("generations"))
	mux.HandleFunc("GET "+publicVideoPrefix+"/tasks", g.handle("tasks"))
	return mux
}

func (g *videoGateway) handle(operation string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		key := requestAPIKey(r.Header)
		if key == "" {
			writeVideoError(w, http.StatusUnauthorized, "ordinary CPA API key required")
			return
		}
		keys, err := loadAPIKeys(g.configPath)
		if err != nil {
			writeVideoError(w, http.StatusServiceUnavailable, "could not load CPA API key configuration")
			return
		}
		if !authorizedAPIKey(key, keys) {
			writeVideoError(w, http.StatusUnauthorized, "invalid ordinary CPA API key")
			return
		}

		query := url.Values{}
		index := strings.TrimSpace(r.URL.Query().Get("auth_index"))
		if index != "" {
			query.Set("auth_index", index)
		}
		var body []byte
		var taskID string
		switch operation {
		case "generations":
			body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxVideoJSON))
			if err != nil {
				var limit *http.MaxBytesError
				if errors.As(err, &limit) {
					writeVideoError(w, http.StatusRequestEntityTooLarge, "video request exceeds 4 MiB")
				} else {
					writeVideoError(w, http.StatusBadRequest, "could not read video request")
				}
				return
			}
		case "tasks":
			taskID = r.URL.Query().Get("task_id")
			task, ok := g.openTask(key, taskID)
			if !ok || (index != "" && index != task.AuthIndex) {
				writeVideoError(w, http.StatusNotFound, "unknown WorkBuddy video task")
				return
			}
			query.Set("task_id", task.ID)
			query.Set("auth_index", task.AuthIndex)
		}

		target := g.cpaURL.JoinPath(cpaVideoPrefix, operation)
		target.RawQuery = query.Encode()
		upstream, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
		if err != nil {
			writeVideoError(w, http.StatusBadGateway, "could not construct CPA video request")
			return
		}
		upstream.Header.Set("Authorization", "Bearer "+g.managementKey)
		upstream.Header.Set("Accept", "application/json")
		if operation == "generations" {
			upstream.Header.Set("Content-Type", "application/json")
		}
		response, err := g.client.Do(upstream)
		if err != nil {
			writeVideoError(w, http.StatusBadGateway, "CPA video backend did not respond")
			return
		}
		defer response.Body.Close()
		if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden ||
			(response.StatusCode >= 300 && response.StatusCode < 400) {
			writeVideoError(w, http.StatusBadGateway, "CPA video backend rejected the gateway request")
			return
		}
		raw, err := io.ReadAll(io.LimitReader(response.Body, maxVideoJSON+1))
		if err != nil || len(raw) > maxVideoJSON || !json.Valid(raw) {
			writeVideoError(w, http.StatusBadGateway, "invalid CPA video backend response")
			return
		}
		if response.StatusCode >= 200 && response.StatusCode < 300 && operation != "models" {
			raw, err = g.publicTaskResponse(key, taskID, raw)
			if err != nil {
				writeVideoError(w, http.StatusBadGateway, "invalid CPA video task response")
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(response.StatusCode)
		_, _ = w.Write(raw)
	}
}

type videoTaskRef struct {
	ID        string `json:"id"`
	AuthIndex string `json:"auth_index"`
}

func (g *videoGateway) publicTaskResponse(key, publicID string, raw []byte) ([]byte, error) {
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, errors.New("invalid CPA video task object")
	}
	if publicID == "" {
		var ref videoTaskRef
		if err := json.Unmarshal(raw, &ref); err != nil || ref.ID == "" || ref.AuthIndex == "" {
			return nil, errors.New("CPA video submission lacks a task ID or credential index")
		}
		payload, err := json.Marshal(ref)
		if err != nil {
			return nil, err
		}
		encode := base64.RawURLEncoding.EncodeToString
		publicID = encode(payload) + "." + encode(g.taskSignature(key, payload))
	}
	out["id"], _ = json.Marshal(publicID)
	return json.Marshal(out)
}

func (g *videoGateway) openTask(key, token string) (videoTaskRef, bool) {
	var ref videoTaskRef
	data, signature, ok := strings.Cut(token, ".")
	if !ok || len(token) > 8192 {
		return ref, false
	}
	decode := base64.RawURLEncoding.Strict().DecodeString
	payload, err := decode(data)
	if err != nil {
		return ref, false
	}
	mac, err := decode(signature)
	if err != nil || !hmac.Equal(mac, g.taskSignature(key, payload)) {
		return ref, false
	}
	if err := json.Unmarshal(payload, &ref); err != nil {
		return ref, false
	}
	return ref, ref.ID != "" && ref.AuthIndex != ""
}

func (g *videoGateway) taskSignature(key string, payload []byte) []byte {
	mac := hmac.New(sha256.New, []byte(g.managementKey))
	mac.Write([]byte("workbuddy-video-task/v1\x00"))
	fingerprint := sha256.Sum256([]byte(key))
	mac.Write(fingerprint[:])
	mac.Write(payload)
	return mac.Sum(nil)
}

func writeVideoError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
