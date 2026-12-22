// Copyright 2026 Google LLC
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleHealthz(t *testing.T) {
	b := &broker{logger: slog.New(slog.NewJSONHandler(io.Discard, nil))}

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	b.handleHealthz(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}

	badReq := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	badRec := httptest.NewRecorder()
	b.handleHealthz(badRec, badReq)
	if badRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", badRec.Code)
	}
}

func TestHandleJITConfigOrg(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}

	var gotTokenReq map[string]any
	var gotJITReq map[string]any
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/999/access_tokens":
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "Bearer ") {
				t.Fatalf("missing Bearer JWT")
			}
			// Verify the RS256 JWT signature cryptographically.
			token := strings.TrimPrefix(auth, "Bearer ")
			parts := strings.Split(token, ".")
			if len(parts) != 3 {
				t.Fatalf("expected 3 JWT segments, got %d", len(parts))
			}
			sig, err := base64.RawURLEncoding.DecodeString(parts[2])
			if err != nil {
				t.Fatalf("decode JWT signature: %v", err)
			}
			digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
			if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
				t.Fatalf("invalid JWT signature: %v", err)
			}
			// Verify iss claim is serialized as an integer.
			payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatalf("decode JWT payload: %v", err)
			}
			var claims map[string]any
			if err := json.Unmarshal(payloadBytes, &claims); err != nil {
				t.Fatalf("unmarshal JWT claims: %v", err)
			}
			if iss, ok := claims["iss"].(float64); !ok || iss != 12345 {
				t.Fatalf("expected numeric iss claim 12345, got %T (%v)", claims["iss"], claims["iss"])
			}
			if err := json.NewDecoder(r.Body).Decode(&gotTokenReq); err != nil {
				t.Fatalf("decode access token request: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_mock_install_token"}`))
		case "/orgs/example-org/actions/runners/generate-jitconfig":
			if r.Header.Get("Authorization") != "Bearer ghs_mock_install_token" {
				t.Errorf("unexpected auth header: %s", r.Header.Get("Authorization"))
			}
			if err := json.NewDecoder(r.Body).Decode(&gotJITReq); err != nil {
				t.Errorf("decode jit req: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"encoded_jit_config":"bW9jay1qaXQtY29uZmln"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghServer.Close()

	b := &broker{
		cfg: config{
			apiURL:         ghServer.URL,
			appID:          12345,
			installationID: "999",
			org:            "example-org",
			runnerGroupID:  2,
			runnerLabels:   []string{"self-hosted", "cloud-run"},
		},
		httpClient: ghServer.Client(),
		logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		privateKey: key,
	}

	req := httptest.NewRequest(http.MethodPost, "/jit-config", strings.NewReader(`{"org":"attacker"}`))
	rec := httptest.NewRecorder()
	b.handleJITConfig(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("expected Cache-Control: no-store, got %q", rec.Header().Get("Cache-Control"))
	}

	perms, ok := gotTokenReq["permissions"].(map[string]any)
	if !ok || perms["organization_self_hosted_runners"] != "write" {
		t.Fatalf("expected scoped organization_self_hosted_runners permission, got %v", gotTokenReq)
	}

	var resp jitResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.EncodedJITConfig != "bW9jay1qaXQtY29uZmln" {
		t.Fatalf("unexpected encoded_jit_config: %q", resp.EncodedJITConfig)
	}
	if !strings.HasPrefix(resp.RunnerName, "cloud-run-") {
		t.Fatalf("unexpected runner_name: %q", resp.RunnerName)
	}
	if gotJITReq["runner_group_id"] != float64(2) {
		t.Fatalf("expected runner_group_id=2, got %v", gotJITReq["runner_group_id"])
	}
}

func TestHandleJITConfigRepo(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}

	var gotTokenReq map[string]any
	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations/777/access_tokens":
			if err := json.NewDecoder(r.Body).Decode(&gotTokenReq); err != nil {
				t.Fatalf("decode access token request: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"token":"ghs_repo_token"}`))
		case "/repos/example-org/example-repo/actions/runners/generate-jitconfig":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"encoded_jit_config":"cmVwby1qaXQ="}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghServer.Close()

	b := &broker{
		cfg: config{
			apiURL:         ghServer.URL,
			appID:          12345,
			installationID: "777",
			repo:           "example-org/example-repo",
			runnerGroupID:  1,
			runnerLabels:   []string{"self-hosted", "cloud-run"},
		},
		httpClient: ghServer.Client(),
		logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		privateKey: key,
	}

	req := httptest.NewRequest(http.MethodPost, "/jit-config", nil)
	rec := httptest.NewRecorder()
	b.handleJITConfig(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	repos, ok := gotTokenReq["repositories"].([]any)
	if !ok || len(repos) != 1 || repos[0] != "example-repo" {
		t.Fatalf("expected single-repo token scoping, got %v", gotTokenReq)
	}
}

func TestHandleJITConfigMethodAndErrors(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}

	ghServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"message":"sensitive upstream details"}`))
	}))
	defer ghServer.Close()

	b := &broker{
		cfg: config{
			apiURL:         ghServer.URL,
			appID:          12345,
			installationID: "999",
			org:            "example-org",
			runnerGroupID:  1,
			runnerLabels:   []string{"self-hosted"},
		},
		httpClient: ghServer.Client(),
		logger:     slog.New(slog.NewJSONHandler(io.Discard, nil)),
		privateKey: key,
	}

	getReq := httptest.NewRequest(http.MethodGet, "/jit-config", nil)
	getRec := httptest.NewRecorder()
	b.handleJITConfig(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", getRec.Code)
	}

	postReq := httptest.NewRequest(http.MethodPost, "/jit-config", nil)
	postRec := httptest.NewRecorder()
	b.handleJITConfig(postRec, postReq)
	if postRec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502, got %d", postRec.Code)
	}
	if strings.Contains(postRec.Body.String(), "sensitive upstream details") {
		t.Fatalf("response leaked upstream error details: %s", postRec.Body.String())
	}
}

func TestLoadRSAPrivateKey(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate RSA key: %v", err)
	}
	dir := t.TempDir()

	pkcs1Path := filepath.Join(dir, "pkcs1.pem")
	pkcs1PEM := pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	})
	if err := os.WriteFile(pkcs1Path, pkcs1PEM, 0o600); err != nil {
		t.Fatalf("write pkcs1: %v", err)
	}
	if _, err := loadRSAPrivateKey(pkcs1Path); err != nil {
		t.Fatalf("load PKCS1 key: %v", err)
	}

	pkcs8Bytes, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal pkcs8: %v", err)
	}
	pkcs8Path := filepath.Join(dir, "pkcs8.pem")
	pkcs8PEM := pem.EncodeToMemory(&pem.Block{
		Type:  "PRIVATE KEY",
		Bytes: pkcs8Bytes,
	})
	if err := os.WriteFile(pkcs8Path, pkcs8PEM, 0o600); err != nil {
		t.Fatalf("write pkcs8: %v", err)
	}
	if _, err := loadRSAPrivateKey(pkcs8Path); err != nil {
		t.Fatalf("load PKCS8 key: %v", err)
	}

	badPath := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(badPath, []byte("not-a-pem"), 0o600); err != nil {
		t.Fatalf("write bad pem: %v", err)
	}
	if _, err := loadRSAPrivateKey(badPath); err == nil {
		t.Fatalf("expected error for invalid PEM")
	}
}

func TestLoadConfigValidation(t *testing.T) {
	baseEnv := map[string]string{
		"GITHUB_ORG":                 "example-org",
		"GITHUB_APP_ID":              "12345",
		"GITHUB_APP_INSTALLATION_ID": "67890",
		"RUNNER_GROUP_ID":            "1",
		"RUNNER_LABELS":              "self-hosted,cloud-run",
		"GITHUB_API_URL":             "https://api.github.com",
		"PORT":                       "8080",
	}

	cases := []struct {
		name      string
		overrides map[string]string
		wantErr   bool
	}{
		{name: "valid org config", overrides: map[string]string{}, wantErr: false},
		{name: "valid repo config", overrides: map[string]string{"GITHUB_ORG": "", "GITHUB_REPO": "owner/repo"}, wantErr: false},
		{name: "both org and repo", overrides: map[string]string{"GITHUB_REPO": "owner/repo"}, wantErr: true},
		{name: "neither org nor repo", overrides: map[string]string{"GITHUB_ORG": ""}, wantErr: true},
		{name: "repo path traversal", overrides: map[string]string{"GITHUB_ORG": "", "GITHUB_REPO": "owner/.."}, wantErr: true},
		{name: "non-numeric app id", overrides: map[string]string{"GITHUB_APP_ID": "abc"}, wantErr: true},
		{name: "non-https api url", overrides: map[string]string{"GITHUB_API_URL": "http://api.github.com"}, wantErr: true},
		{name: "invalid runner group id", overrides: map[string]string{"RUNNER_GROUP_ID": "0"}, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for k, v := range baseEnv {
				t.Setenv(k, v)
			}
			t.Setenv("GITHUB_REPO", "")
			for k, v := range tc.overrides {
				t.Setenv(k, v)
			}
			_, err := loadConfig()
			if (err != nil) != tc.wantErr {
				t.Fatalf("loadConfig() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
