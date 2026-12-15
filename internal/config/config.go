// Package config loads and validates runtime configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Config holds the application configuration loaded from the environment.
type Config struct {
	DataDir      string
	Port         string
	BaseURL      string
	CookieSecure bool
}

// Load reads configuration from process environment variables.
func Load() (Config, error) {
	return LoadFrom(os.LookupEnv)
}

// LoadFrom reads configuration using the supplied lookup function.
func LoadFrom(lookup func(string) (string, bool)) (Config, error) {
	dataDir, _ := lookup("DATA_DIR")
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return Config{}, errors.New("DATA_DIR is required")
	}

	port, ok := lookup("PORT")
	port = strings.TrimSpace(port)
	if !ok || port == "" {
		port = "8080"
	}
	portNum, err := strconv.Atoi(port)
	if err != nil || portNum < 1 || portNum > 65535 {
		return Config{}, fmt.Errorf("invalid PORT %q: must be an integer between 1 and 65535", port)
	}

	baseURL, _ := lookup("BASE_URL")
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")

	cookieSecureRaw, _ := lookup("COOKIE_SECURE")
	cookieSecure, err := parseBool(strings.TrimSpace(cookieSecureRaw))
	if err != nil {
		return Config{}, fmt.Errorf("invalid COOKIE_SECURE %q: %w", cookieSecureRaw, err)
	}

	return Config{
		DataDir:      dataDir,
		Port:         strconv.Itoa(portNum),
		BaseURL:      baseURL,
		CookieSecure: cookieSecure,
	}, nil
}

// Addr returns the TCP listen address in ":PORT" form.
func (c Config) Addr() string {
	return ":" + c.Port
}

func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "", "false", "0", "no":
		return false, nil
	case "true", "1", "yes":
		return true, nil
	default:
		return false, errors.New("expected true or false")
	}
}
