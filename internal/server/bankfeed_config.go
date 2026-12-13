// SPDX-License-Identifier: MIT

//go:build !js || !wasm

package server

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/monstercameron/CashFlux/internal/plaid"
)

const (
	// plaidDefaultItemLimit is how many bank logins (Items) Plaid's Trial
	// plan allows in total. Removing one does not give it back.
	plaidDefaultItemLimit = 10
	// plaidDefaultPollInterval is how often each login is checked when no
	// webhook arrives.
	plaidDefaultPollInterval = 4 * time.Hour
	// plaidMinPollInterval is the shortest poll interval accepted.
	plaidMinPollInterval = 15 * time.Minute
)

// PlaidConfig is the bank feed's Plaid configuration (docs/BANK_FEED_PLAID.md).
// The feed is on only when the client id and secret are set; it then also
// needs the server master key, which encrypts the access tokens at rest.
type PlaidConfig struct {
	// ClientID and Secret are the team's Plaid credentials; Secret is the
	// secret of the environment in use.
	ClientID string
	Secret   string
	// Env is "sandbox" or "production".
	Env string
	// WebhookURL is where Plaid sends its notices; empty for none, in which
	// case the poller alone keeps logins fresh.
	WebhookURL string
	// PollInterval is how often each login is checked.
	PollInterval time.Duration
	// ItemLimit is how many logins the plan allows in total; 0 means no limit.
	ItemLimit int
	// BaseURL overrides Plaid's API address, for tests.
	BaseURL string
}

// Enabled reports whether the bank feed is configured.
func (p PlaidConfig) Enabled() bool {
	return strings.TrimSpace(p.ClientID) != "" && strings.TrimSpace(p.Secret) != ""
}

// apiBaseURL is the API address the client talks to.
func (p PlaidConfig) apiBaseURL() string {
	if p.BaseURL != "" {
		return p.BaseURL
	}
	return plaid.BaseURL(p.Env)
}

func plaidConfigFromEnv() PlaidConfig {
	cfg := PlaidConfig{
		ClientID:     strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_PLAID_CLIENT_ID")),
		Secret:       strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_PLAID_SECRET")),
		Env:          strings.ToLower(envOr("CASHFLUX_SERVER_PLAID_ENV", plaid.EnvSandbox)),
		WebhookURL:   strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_PLAID_WEBHOOK_URL")),
		PollInterval: plaidDefaultPollInterval,
		ItemLimit:    plaidDefaultItemLimit,
		BaseURL:      strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_PLAID_BASE_URL")),
	}
	if raw := strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_PLAID_POLL_INTERVAL")); raw != "" {
		// An unreadable value becomes 0, which validate refuses.
		cfg.PollInterval, _ = time.ParseDuration(raw)
	}
	if raw := strings.TrimSpace(os.Getenv("CASHFLUX_SERVER_PLAID_ITEM_LIMIT")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			n = -1
		}
		cfg.ItemLimit = n
	}
	return cfg
}

// validate checks a configured feed against the server's master key.
func (p PlaidConfig) validate(masterKey string) error {
	hasID, hasSecret := strings.TrimSpace(p.ClientID) != "", strings.TrimSpace(p.Secret) != ""
	if hasID != hasSecret {
		return fmt.Errorf("server: plaid needs both CASHFLUX_SERVER_PLAID_CLIENT_ID and CASHFLUX_SERVER_PLAID_SECRET")
	}
	if !p.Enabled() {
		return nil
	}
	if p.Env != plaid.EnvSandbox && p.Env != plaid.EnvProduction {
		return fmt.Errorf("server: plaid env must be sandbox or production, not %q", p.Env)
	}
	if masterKey == "" {
		return fmt.Errorf("server: plaid needs CASHFLUX_SERVER_MASTER_KEY to store bank access tokens encrypted")
	}
	if p.PollInterval < plaidMinPollInterval {
		return fmt.Errorf("server: plaid poll interval must be a duration of at least %s", plaidMinPollInterval)
	}
	if p.ItemLimit < 0 {
		return fmt.Errorf("server: plaid item limit must be a whole number, 0 for no limit")
	}
	if p.WebhookURL != "" {
		u, err := url.Parse(p.WebhookURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("server: plaid webhook URL must be an absolute https URL")
		}
	}
	if p.BaseURL != "" {
		u, err := url.Parse(p.BaseURL)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("server: plaid base URL must be an absolute URL")
		}
	}
	return nil
}
