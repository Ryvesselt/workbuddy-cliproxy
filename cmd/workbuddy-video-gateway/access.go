package main

import (
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"net/http"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

func loadAPIKeys(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var config struct {
		LegacyKeys yaml.Node `yaml:"api-keys"`
		Access     struct {
			Keys yaml.Node `yaml:"api-keys"`
		} `yaml:"access"`
	}
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return nil, err
	}
	keys := config.Access.Keys
	if keys.Kind == 0 {
		keys = config.LegacyKeys
	}
	if keys.Kind == 0 || keys.Tag == "!!null" || keys.Kind == yaml.MappingNode && config.Access.Keys.Kind == 0 {
		// Modern top-level mappings contain provider credentials. Frontend keys
		// are read only from access.api-keys or the legacy top-level list.
		return nil, nil
	}
	if keys.Kind != yaml.SequenceNode {
		return nil, errors.New("ordinary API keys must be a list")
	}
	result := make([]string, 0, len(keys.Content))
	for _, item := range keys.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != "!!str" {
			return nil, errors.New("ordinary API keys must be strings")
		}
		if key := strings.TrimSpace(item.Value); key != "" {
			result = append(result, key)
		}
	}
	return result, nil
}

func requestAPIKey(header http.Header) string {
	auth := header.Values("Authorization")
	alternate := header.Values("X-API-Key")
	if len(auth) > 1 || len(alternate) > 1 {
		return ""
	}
	key := strings.TrimSpace(header.Get("X-API-Key"))
	if len(auth) == 1 {
		fields := strings.Fields(auth[0])
		if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") ||
			(key != "" && !sameKey(key, fields[1])) {
			return ""
		}
		key = fields[1]
	}
	return key
}

func sameKey(left, right string) bool {
	leftHash, rightHash := sha256.Sum256([]byte(left)), sha256.Sum256([]byte(right))
	return subtle.ConstantTimeCompare(leftHash[:], rightHash[:]) == 1
}

func authorizedAPIKey(provided string, keys []string) bool {
	matched := false
	for _, key := range keys {
		if sameKey(provided, key) {
			matched = true
		}
	}
	return matched
}
