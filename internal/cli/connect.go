// Copied from veeam-vpc-restore@14e0e58 internal/cli/connect.go; changed: the import paths; V2V_URL, V2V_TOKEN, V2V_IAM_URL, V2V_CA_FILE and V2V_TLS_FINGERPRINT, and IC_API_KEY for IBMCLOUD_API_KEY; the exchange is a Deps field, so a test can replace it; no public client for a version call.

package cli

import (
	"net/http"
	"time"

	"github.com/IBM/go-sdk-core/v5/core"

	"github.com/neil1taylor/vsphere-2-vpc/internal/client"
	"github.com/neil1taylor/vsphere-2-vpc/internal/help"
	"github.com/neil1taylor/vsphere-2-vpc/internal/tlsutil"
)

// exchangeAPIKey swaps the user's own IBM Cloud API key for an IAM access token.
func exchangeAPIKey(apiKey, iamURL string) (string, error) {
	return exchangeAPIKeyWithin(apiKey, iamURL, iamTimeout)
}

// iamTimeout is how long the exchange waits for IAM, so a laptop with no route to IAM fails instead of hanging.
const iamTimeout = 20 * time.Second

func exchangeAPIKeyWithin(apiKey, iamURL string, timeout time.Duration) (string, error) {
	return (&core.IamAuthenticator{ApiKey: apiKey, URL: iamURL, Client: &http.Client{Timeout: timeout}}).GetToken()
}

// clientFromEnvWith builds the client from V2V_URL, a token (V2V_TOKEN, or the user's IC_API_KEY
// exchanged for one) and the TLS trust settings (V2V_CA_FILE or V2V_TLS_FINGERPRINT).
func clientFromEnvWith(getenv func(string) string, exchange func(apiKey, iamURL string) (string, error)) (*client.Client, error) {
	url := getenv("V2V_URL")
	if url == "" {
		return nil, help.Errorf("cli-url-not-set")
	}
	tlsCfg, err := tlsutil.ClientConfig(getenv("V2V_CA_FILE"), getenv("V2V_TLS_FINGERPRINT"))
	if err != nil {
		return nil, err
	}
	token := getenv("V2V_TOKEN")
	fromEnv := token != ""
	if token == "" {
		key := getenv("IC_API_KEY")
		if key == "" {
			return nil, help.Errorf("cli-no-login")
		}
		if token, err = exchange(key, getenv("V2V_IAM_URL")); err != nil {
			return nil, help.Errorf("cli-api-key-exchange-failed", err)
		}
	}
	return client.New(client.Config{BaseURL: url, Token: token, TokenFromEnv: fromEnv, HTTP: &http.Client{Transport: &http.Transport{TLSClientConfig: tlsCfg}}}), nil
}
