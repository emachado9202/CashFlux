// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"fmt"
	"os"
	"strings"
	"time"
)

// Teller environments.
const (
	tellerEnvSandbox     = "sandbox"
	tellerEnvDevelopment = "development"
	tellerEnvProduction  = "production"
)

// tellerDevelopmentLimit is how many enrollments Teller's free development
// environment allows in total. Deleting one does not give it back.
const tellerDevelopmentLimit = 100

// TellerConfig is the bank feed's Teller configuration
// (docs/TELLER_BANK_FEED.md). The feed is off when AppID is empty.
type TellerConfig struct {
	// AppID is the Teller application id ("app_…").
	AppID string
	// Env is "sandbox", "development" or "production".
	Env string
	// CertFile and KeyFile are the PEM client certificate and private key
	// Teller issued; required outside the sandbox.
	CertFile string
	KeyFile  string
	// SigningKey is the Token Signing Key that verifies Teller Connect results.
	SigningKey string
	// WebhookSecret verifies Teller's webhook signatures. Webhooks are refused
	// when it is empty.
	WebhookSecret string
	// PollInterval is how often each connection is fetched.
	PollInterval time.Duration
	// BaseURL overrides Teller's API address, for tests.
	BaseURL string
}

// Enabled reports whether the bank feed is configured.
func (t TellerConfig) Enabled() bool { return strings.TrimSpace(t.AppID) != "" }

// EnrollmentLimit is Teller's enrollment limit for the environment, or 0 for none.
func (t TellerConfig) EnrollmentLimit() int {
	if t.Env == tellerEnvDevelopment {
		return tellerDevelopmentLimit
	}
	return 0
}

func tellerConfigFromEnv() TellerConfig {
	poll := 4 * time.Hour
	if raw := strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_POLL_INTERVAL")); raw != "" {
		if d, err := time.ParseDuration(raw); err == nil {
			poll = d
		}
	}
	return TellerConfig{
		AppID:         strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_APP_ID")),
		Env:           strings.ToLower(envOr("CASHFLUX_SERVER_TELLER_ENV", tellerEnvSandbox)),
		CertFile:      strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_CERT_FILE")),
		KeyFile:       strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_KEY_FILE")),
		SigningKey:    strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_SIGNING_KEY")),
		WebhookSecret: strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_WEBHOOK_SECRET")),
		PollInterval:  poll,
		BaseURL:       strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_TELLER_BASE_URL")),
	}
}

// validate checks a configured feed. masterKey must be set, because access
// tokens are stored encrypted under it.
func (t TellerConfig) validate(masterKey string) error {
	if !t.Enabled() {
		return nil
	}
	switch t.Env {
	case tellerEnvSandbox, tellerEnvDevelopment, tellerEnvProduction:
	default:
		return fmt.Errorf("server: teller env must be sandbox, development or production, not %q", t.Env)
	}
	if t.Env != tellerEnvSandbox && (t.CertFile == "" || t.KeyFile == "") {
		return fmt.Errorf("server: teller %s needs CASHFLUX_SERVER_TELLER_CERT_FILE and CASHFLUX_SERVER_TELLER_KEY_FILE", t.Env)
	}
	if t.SigningKey == "" {
		return fmt.Errorf("server: teller needs CASHFLUX_SERVER_TELLER_SIGNING_KEY to verify linked banks")
	}
	if masterKey == "" {
		return fmt.Errorf("server: teller needs CASHFLUX_SERVER_MASTER_KEY to store bank access tokens encrypted")
	}
	if t.PollInterval < 15*time.Minute {
		return fmt.Errorf("server: teller poll interval must be at least 15m")
	}
	return nil
}
