package main

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

func main() {
	cpaURL, err := url.Parse(strings.TrimSpace(os.Getenv("CPA_BASE_URL")))
	if err != nil || cpaURL.Hostname() == "" || (cpaURL.Scheme != "http" && cpaURL.Scheme != "https") ||
		cpaURL.User != nil || (cpaURL.Path != "" && cpaURL.Path != "/") || cpaURL.RawQuery != "" || cpaURL.Fragment != "" {
		log.Fatal("CPA_BASE_URL must be an HTTP(S) origin, for example http://127.0.0.1:8317")
	}
	cpaURL.Path = ""
	key, err := managementKey()
	if err != nil {
		log.Fatal(err)
	}
	configPath := strings.TrimSpace(os.Getenv("CPA_CONFIG_FILE"))
	if configPath == "" {
		log.Fatal("CPA_CONFIG_FILE must point to CPA's config.yaml")
	}
	if keys, err := loadAPIKeys(configPath); err != nil || len(keys) == 0 {
		log.Fatal("CPA_CONFIG_FILE must be readable and contain ordinary API keys")
	}
	address := strings.TrimSpace(os.Getenv("WORKBUDDY_VIDEO_LISTEN"))
	if address == "" {
		address = "127.0.0.1:8320"
	}
	gateway := &videoGateway{
		cpaURL:        cpaURL,
		configPath:    configPath,
		managementKey: key,
		client: &http.Client{
			Timeout: 35 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	server := &http.Server{
		Addr:              address,
		Handler:           gateway.routes(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      75 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
	}
	log.Printf("WorkBuddy video API listening on %s", address)
	log.Fatal(server.ListenAndServe())
}

func managementKey() (string, error) {
	key := strings.TrimSpace(os.Getenv("CPA_MANAGEMENT_KEY"))
	if path := strings.TrimSpace(os.Getenv("CPA_MANAGEMENT_KEY_FILE")); path != "" {
		if key != "" {
			return "", errors.New("set only one of CPA_MANAGEMENT_KEY and CPA_MANAGEMENT_KEY_FILE")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", errors.New("could not read CPA_MANAGEMENT_KEY_FILE")
		}
		key = strings.TrimSpace(string(raw))
	}
	if key == "" {
		return "", errors.New("set CPA_MANAGEMENT_KEY or CPA_MANAGEMENT_KEY_FILE")
	}
	return key, nil
}
