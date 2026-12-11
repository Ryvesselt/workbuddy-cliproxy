package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v7/sdk/pluginapi"
)

const (
	videoRoutePrefix    = "/workbuddy/videos"
	videoModelsRoute    = videoRoutePrefix + "/models"
	videoGenerateRoute  = videoRoutePrefix + "/generations"
	videoTaskRoute      = videoRoutePrefix + "/tasks"
	workBuddyConfigPath = "/v3/config"
	workBuddyAppUA      = "WorkBuddy/5.5.4 WorkBuddy AI/5.5.4 CLI/2.137.1"
	videoResponseLimit  = 4 << 20
)

var videoHTTPClient = &http.Client{
	Timeout: 25 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func videoRoutes() any {
	return struct {
		Routes []pluginapi.ManagementRoute `json:"routes"`
	}{Routes: []pluginapi.ManagementRoute{
		{Method: http.MethodGet, Path: videoModelsRoute},
		{Method: http.MethodPost, Path: videoGenerateRoute},
		{Method: http.MethodGet, Path: videoTaskRoute},
	}}
}

func handleVideoManagement(raw []byte) ([]byte, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	return okEnvelope(serveVideo(req, hostCall, videoHTTPClient, upstreamBase))
}

type videoHostCall func(method string, request []byte) ([]byte, error)

func serveVideo(req pluginapi.ManagementRequest, call videoHostCall, client *http.Client, baseURL string) pluginapi.ManagementResponse {
	var upstreamPath string
	var upstreamBody []byte
	taskID := strings.TrimSpace(req.Query.Get("task_id"))
	authIndex := strings.TrimSpace(req.Query.Get("auth_index"))
	switch {
	case req.Method == http.MethodGet && req.Path == "/v0/management"+videoModelsRoute:
		upstreamPath = workBuddyConfigPath
	case req.Method == http.MethodPost && req.Path == "/v0/management"+videoGenerateRoute:
		var err error
		upstreamBody, err = videoGenerationBody(req.Body)
		if err != nil {
			return videoError(http.StatusBadRequest, err.Error())
		}
		upstreamPath = "/v2/videos/generations"
	case req.Method == http.MethodGet && req.Path == "/v0/management"+videoTaskRoute:
		if taskID == "" || authIndex == "" {
			return videoError(http.StatusBadRequest, "task_id and auth_index are required")
		}
		upstreamPath = "/v2/videos/tasks"
		upstreamBody, _ = json.Marshal(map[string]string{"task_id": taskID})
	default:
		return videoError(http.StatusNotFound, "unknown WorkBuddy video route")
	}

	auth, index, err := videoCredential(call, authIndex)
	if err != nil {
		return videoError(err.status, err.message)
	}
	method := http.MethodGet
	if upstreamBody != nil {
		method = http.MethodPost
	}
	data, err := callVideoUpstream(client, method, baseURL+upstreamPath, auth, upstreamBody)
	if err != nil {
		return videoError(err.status, err.message)
	}

	switch upstreamPath {
	case workBuddyConfigPath:
		models, err := videoModels(data)
		if err != nil {
			return videoError(http.StatusBadGateway, "invalid WorkBuddy video catalog")
		}
		return videoJSON(http.StatusOK, map[string]any{"auth_index": index, "data": models})
	case "/v2/videos/generations":
		var submitted struct{ ID string }
		if json.Unmarshal(data, &submitted) != nil || strings.TrimSpace(submitted.ID) == "" {
			return videoError(http.StatusBadGateway, "WorkBuddy did not return a video task ID")
		}
		return videoJSON(http.StatusAccepted, map[string]string{
			"id": submitted.ID, "status": "queued", "auth_index": index,
		})
	default:
		task, err := parseVideoTask(data)
		if err != nil {
			return videoError(http.StatusBadGateway, "invalid WorkBuddy video task response")
		}
		task.ID = taskID
		return videoJSON(http.StatusOK, task)
	}
}

type videoAPIError struct {
	status  int
	message string
}

func videoCredential(call videoHostCall, index string) (*storedAuth, string, *videoAPIError) {
	var list struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := videoHostResult(call, pluginabi.MethodHostAuthList, nil, &list); err != nil {
		return nil, "", &videoAPIError{http.StatusBadGateway, "CPA could not list WorkBuddy credentials"}
	}
	var candidates []string
	for _, file := range list.Files {
		if file.Disabled || file.RuntimeOnly || file.AuthIndex == "" ||
			firstNonEmpty(file.Provider, file.Type) != providerName {
			continue
		}
		if index == "" || index == file.AuthIndex {
			candidates = append(candidates, file.AuthIndex)
		}
	}
	switch len(candidates) {
	case 0:
		return nil, "", &videoAPIError{http.StatusNotFound, "no matching enabled WorkBuddy credential"}
	case 1:
		index = candidates[0]
	default:
		return nil, "", &videoAPIError{http.StatusBadRequest, "set auth_index when multiple WorkBuddy credentials are enabled"}
	}
	var stored pluginapi.HostAuthGetResponse
	if err := videoHostResult(call, pluginabi.MethodHostAuthGet, pluginapi.HostAuthGetRequest{AuthIndex: index}, &stored); err != nil {
		return nil, "", &videoAPIError{http.StatusBadGateway, "CPA could not read the WorkBuddy credential"}
	}
	auth, err := parseStored(stored.JSON)
	if err != nil {
		return nil, "", &videoAPIError{http.StatusBadGateway, "WorkBuddy credential has no usable access token"}
	}
	return auth, index, nil
}

func videoHostResult(call videoHostCall, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	if in == nil {
		body = nil
	}
	raw, err := call(method, body)
	if err != nil {
		return err
	}
	var result envelope
	if err := json.Unmarshal(raw, &result); err != nil {
		return err
	}
	if !result.OK {
		return fmt.Errorf("host callback %s failed", method)
	}
	return json.Unmarshal(result.Result, out)
}

func videoGenerationBody(raw []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, fmt.Errorf("expected a JSON video generation request")
	}
	for _, field := range []string{"model", "prompt"} {
		var value string
		if json.Unmarshal(fields[field], &value) != nil || strings.TrimSpace(value) == "" {
			return nil, fmt.Errorf("%s is required", field)
		}
	}
	if rawSeconds, present := fields["seconds"]; present {
		var seconds int
		if json.Unmarshal(rawSeconds, &seconds) != nil || seconds <= 0 {
			return nil, fmt.Errorf("seconds must be a positive integer")
		}
	} else {
		fields["seconds"] = json.RawMessage("5")
	}
	fields["watermark"] = json.RawMessage("true")
	return json.Marshal(fields)
}

func callVideoUpstream(client *http.Client, method, target string, auth *storedAuth, body []byte) (json.RawMessage, *videoAPIError) {
	req, err := http.NewRequest(method, target, bytes.NewReader(body))
	if err != nil {
		return nil, &videoAPIError{http.StatusBadGateway, "invalid WorkBuddy upstream request"}
	}
	backendHeaders(req, auth)
	req.Header.Set("User-Agent", workBuddyAppUA)
	req.Header.Del("Origin")
	req.Header.Del("Referer")
	req.Header.Del("X-Refresh-Token")
	resp, err := client.Do(req)
	if err != nil {
		return nil, &videoAPIError{http.StatusBadGateway, "WorkBuddy video request failed before a response was received"}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, videoResponseLimit+1))
	if err != nil || len(raw) > videoResponseLimit {
		return nil, &videoAPIError{http.StatusBadGateway, "could not read WorkBuddy video response"}
	}
	var result apiEnvelope
	decodeErr := json.Unmarshal(raw, &result)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		status := resp.StatusCode
		if status < 400 || status >= 500 {
			status = http.StatusBadGateway
		}
		message := fmt.Sprintf("WorkBuddy video request returned HTTP %d", resp.StatusCode)
		if decodeErr == nil && result.Msg != "" {
			message += ": " + truncate(result.Msg, 500)
		}
		return nil, &videoAPIError{status, message}
	}
	if decodeErr != nil {
		return nil, &videoAPIError{http.StatusBadGateway, "WorkBuddy video response was not valid JSON"}
	}
	if result.Code != 0 {
		return nil, &videoAPIError{http.StatusBadGateway, fmt.Sprintf("WorkBuddy code %d: %s", result.Code, truncate(result.Msg, 500))}
	}
	return result.Data, nil
}

type videoModel struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Tags       []string        `json:"tags"`
	Parameters json.RawMessage `json:"videoGeneration,omitempty"`
}

func isVideoTag(tag string) bool {
	return tag == "text-to-video" || tag == "image-to-video"
}

func videoModels(raw []byte) ([]videoModel, error) {
	var catalog struct {
		Models []struct {
			videoModel
			Disabled bool
			Enabled  *bool
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &catalog); err != nil {
		return nil, err
	}
	if catalog.Models == nil {
		return nil, fmt.Errorf("missing model list")
	}
	models := make([]videoModel, 0)
	for _, row := range catalog.Models {
		if row.ID == "" || row.Disabled || (row.Enabled != nil && !*row.Enabled) {
			continue
		}
		for _, tag := range row.Tags {
			if isVideoTag(tag) {
				models = append(models, row.videoModel)
				break
			}
		}
	}
	return models, nil
}

type videoOutput struct {
	URL string `json:"url"`
}

type videoTask struct {
	ID     string        `json:"id"`
	Status string        `json:"status"`
	Videos []videoOutput `json:"videos,omitempty"`
	Credit *float64      `json:"credit,omitempty"`
	Error  string        `json:"error,omitempty"`
}

func parseVideoTask(raw []byte) (videoTask, error) {
	var response struct {
		Status  string
		Videos  []videoOutput
		Data    []videoOutput
		Credit  *float64
		Usage   struct{ Credit *float64 }
		Message string
		Error   json.RawMessage
	}
	if err := json.Unmarshal(raw, &response); err != nil {
		return videoTask{}, err
	}
	task := videoTask{Status: strings.TrimSpace(response.Status), Credit: response.Usage.Credit}
	if task.Status == "" {
		return task, fmt.Errorf("missing task status")
	}
	if task.Credit == nil {
		task.Credit = response.Credit
	}
	switch task.Status {
	case "failed":
		var detail string
		_ = json.Unmarshal(response.Error, &detail)
		task.Error = firstNonEmpty(detail, response.Message)
	case "completed":
		seen := map[string]bool{}
		for _, output := range append(response.Data, response.Videos...) {
			target, err := url.Parse(output.URL)
			if err == nil && target.Scheme == "https" && target.Hostname() != "" && target.User == nil && !seen[output.URL] {
				task.Videos = append(task.Videos, output)
				seen[output.URL] = true
			}
		}
		if len(task.Videos) == 0 {
			task.Status = "processing"
		}
	}
	return task, nil
}

func videoError(status int, message string) pluginapi.ManagementResponse {
	return videoJSON(status, map[string]string{"error": message})
}

func videoJSON(status int, data any) pluginapi.ManagementResponse {
	body, err := json.Marshal(data)
	if err != nil {
		status = http.StatusInternalServerError
		body = []byte(`{"error":"could not encode WorkBuddy video response"}`)
	}
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers:    http.Header{"Content-Type": {"application/json"}, "Cache-Control": {"no-store"}},
		Body:       body,
	}
}
