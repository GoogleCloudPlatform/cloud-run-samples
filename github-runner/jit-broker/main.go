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

// [START cloudrun_github_jit_broker_main]
package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	validDigits = regexp.MustCompile(`^[0-9]+$`)
	validOrg    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,38})$`)
	validRepo   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,38})/[A-Za-z0-9._-]{1,100}$`)
	validLabel  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

type config struct {
	apiURL         string
	appID          int64
	installationID string
	org            string
	port           string
	privateKeyPath string
	repo           string
	runnerGroupID  int
	runnerLabels   []string
}

type broker struct {
	cfg        config
	httpClient *http.Client
	logger     *slog.Logger
	privateKey *rsa.PrivateKey
}

type jitResponse struct {
	EncodedJITConfig string `json:"encoded_jit_config"`
	RunnerName       string `json:"runner_name"`
}

func loadConfig() (config, error) {
	org := strings.TrimSpace(os.Getenv("GITHUB_ORG"))
	repo := strings.TrimSpace(os.Getenv("GITHUB_REPO"))
	if (org == "" && repo == "") || (org != "" && repo != "") {
		return config{}, errors.New("exactly one of GITHUB_ORG or GITHUB_REPO must be set")
	}
	if org != "" && !validOrg.MatchString(org) {
		return config{}, fmt.Errorf("invalid GITHUB_ORG: %q", org)
	}
	if repo != "" {
		if !validRepo.MatchString(repo) {
			return config{}, fmt.Errorf("invalid GITHUB_REPO; expected owner/repo")
		}
		_, repoName, _ := strings.Cut(repo, "/")
		if repoName == "." || repoName == ".." {
			return config{}, fmt.Errorf("invalid GITHUB_REPO; expected owner/repo")
		}
	}

	appIDRaw := strings.TrimSpace(os.Getenv("GITHUB_APP_ID"))
	if !validDigits.MatchString(appIDRaw) {
		return config{}, errors.New("GITHUB_APP_ID must be a numeric GitHub App ID")
	}
	appID, err := strconv.ParseInt(appIDRaw, 10, 64)
	if err != nil || appID < 1 {
		return config{}, errors.New("GITHUB_APP_ID must be a positive integer")
	}

	installID := strings.TrimSpace(os.Getenv("GITHUB_APP_INSTALLATION_ID"))
	if !validDigits.MatchString(installID) {
		return config{}, errors.New("GITHUB_APP_INSTALLATION_ID must be a numeric installation ID")
	}

	groupID := 1
	if raw := strings.TrimSpace(os.Getenv("RUNNER_GROUP_ID")); raw != "" {
		var err error
		groupID, err = strconv.Atoi(raw)
		if err != nil || groupID < 1 {
			return config{}, fmt.Errorf("invalid RUNNER_GROUP_ID: %q", raw)
		}
	}

	rawLabels := strings.TrimSpace(os.Getenv("RUNNER_LABELS"))
	if rawLabels == "" {
		rawLabels = "self-hosted,cloud-run"
	}
	var labels []string
	for _, part := range strings.Split(rawLabels, ",") {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		if !validLabel.MatchString(trimmed) {
			return config{}, fmt.Errorf("invalid label in RUNNER_LABELS: %q", trimmed)
		}
		labels = append(labels, trimmed)
	}
	if len(labels) == 0 {
		return config{}, errors.New("RUNNER_LABELS must contain at least one label")
	}

	keyPath := strings.TrimSpace(os.Getenv("GITHUB_APP_PRIVATE_KEY_PATH"))
	if keyPath == "" {
		keyPath = "/secrets/github-app-private-key"
	}

	apiURL := strings.TrimRight(strings.TrimSpace(os.Getenv("GITHUB_API_URL")), "/")
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}
	parsedAPI, err := url.Parse(apiURL)
	if err != nil || parsedAPI.Scheme != "https" || parsedAPI.Host == "" {
		return config{}, errors.New("GITHUB_API_URL must be a valid https:// URL")
	}

	port := strings.TrimSpace(os.Getenv("PORT"))
	if port == "" {
		port = "8080"
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return config{}, fmt.Errorf("invalid PORT: %q", port)
	}

	return config{
		apiURL:         apiURL,
		appID:          appID,
		installationID: installID,
		org:            org,
		port:           port,
		privateKeyPath: keyPath,
		repo:           repo,
		runnerGroupID:  groupID,
		runnerLabels:   labels,
	}, nil
}

func loadRSAPrivateKey(path string) (*rsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read private key: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("invalid PEM data in private key file")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse RSA private key (PKCS1/PKCS8): %w", err)
	}
	rsaKey, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("private key is not an RSA key")
	}
	return rsaKey, nil
}

func newGitHubHTTPClient() *http.Client {
	var transport *http.Transport
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = t.Clone()
	} else {
		transport = &http.Transport{
			Proxy:             http.ProxyFromEnvironment,
			ForceAttemptHTTP2: true,
		}
	}
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.MinVersion = tls.VersionTLS12

	return &http.Client{
		Timeout:   15 * time.Second,
		Transport: transport,
		// Refuse automatic redirects so bearer tokens are never forwarded to unexpected hosts.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func (b *broker) signAppJWT(now time.Time) (string, error) {
	header, err := json.Marshal(map[string]string{
		"alg": "RS256",
		"typ": "JWT",
	})
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]any{
		"iat": now.Add(-30 * time.Second).Unix(),
		"exp": now.Add(5 * time.Minute).Unix(),
		"iss": b.cfg.appID,
	})
	if err != nil {
		return "", err
	}

	signingInput := base64.RawURLEncoding.EncodeToString(header) + "." +
		base64.RawURLEncoding.EncodeToString(payload)
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, b.privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign JWT: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func (b *broker) githubPost(ctx context.Context, path, token string, body any) ([]byte, error) {
	var bodyReader io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(buf)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.apiURL+path, bodyReader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "cloud-run-jit-broker")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var ghErr struct {
			Message string `json:"message"`
		}
		detail := strings.TrimSpace(string(respBody))
		if err := json.Unmarshal(respBody, &ghErr); err == nil && ghErr.Message != "" {
			detail = ghErr.Message
		} else if len(detail) > 256 {
			detail = detail[:256] + "..."
		}
		return nil, fmt.Errorf("github API %s returned HTTP %d: %s", path, resp.StatusCode, detail)
	}
	return respBody, nil
}

func generateRunnerName() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "cloud-run-" + hex.EncodeToString(buf), nil
}

func (b *broker) accessTokenRequestBody() map[string]any {
	if b.cfg.org != "" {
		return map[string]any{
			"permissions": map[string]string{
				"organization_self_hosted_runners": "write",
			},
		}
	}
	repoName := b.cfg.repo[strings.IndexByte(b.cfg.repo, '/')+1:]
	return map[string]any{
		"repositories": []string{repoName},
		"permissions": map[string]string{
			"administration": "write",
		},
	}
}

func (b *broker) jitConfigPath() string {
	if b.cfg.org != "" {
		return fmt.Sprintf("/orgs/%s/actions/runners/generate-jitconfig", b.cfg.org)
	}
	return fmt.Sprintf("/repos/%s/actions/runners/generate-jitconfig", b.cfg.repo)
}

func (b *broker) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"status":"ok"}`))
}

func (b *broker) handleJITConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Ignore caller-supplied input; org/repo, runner group, and labels are enforced server-side.
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if _, err := io.Copy(io.Discard, r.Body); err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	appJWT, err := b.signAppJWT(time.Now().UTC())
	if err != nil {
		b.logger.Error("failed to sign GitHub App JWT", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	tokenPath := fmt.Sprintf("/app/installations/%s/access_tokens", b.cfg.installationID)
	tokenBody, err := b.githubPost(r.Context(), tokenPath, appJWT, b.accessTokenRequestBody())
	if err != nil {
		b.logger.Error("failed to mint installation token", "error", err)
		http.Error(w, "upstream auth error", http.StatusBadGateway)
		return
	}
	var tokenResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(tokenBody, &tokenResp); err != nil {
		b.logger.Error("failed to unmarshal installation token response", "error", err)
		http.Error(w, "upstream auth error", http.StatusBadGateway)
		return
	}
	if tokenResp.Token == "" {
		b.logger.Error("installation token response contained an empty token")
		http.Error(w, "upstream auth error", http.StatusBadGateway)
		return
	}

	runnerName, err := generateRunnerName()
	if err != nil {
		b.logger.Error("failed to generate runner name", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	jitReq := map[string]any{
		"name":            runnerName,
		"runner_group_id": b.cfg.runnerGroupID,
		"labels":          b.cfg.runnerLabels,
		"work_folder":     "_work",
	}
	jitBody, err := b.githubPost(r.Context(), b.jitConfigPath(), tokenResp.Token, jitReq)
	if err != nil {
		b.logger.Error("failed to generate JIT config", "runner_name", runnerName, "error", err)
		http.Error(w, "upstream jitconfig error", http.StatusBadGateway)
		return
	}
	var ghJIT struct {
		EncodedJITConfig string `json:"encoded_jit_config"`
	}
	if err := json.Unmarshal(jitBody, &ghJIT); err != nil {
		b.logger.Error("failed to unmarshal JIT config response", "runner_name", runnerName, "error", err)
		http.Error(w, "upstream jitconfig error", http.StatusBadGateway)
		return
	}
	if ghJIT.EncodedJITConfig == "" {
		b.logger.Error("JIT config response contained an empty encoded_jit_config", "runner_name", runnerName)
		http.Error(w, "upstream jitconfig error", http.StatusBadGateway)
		return
	}

	b.logger.Info("issued ephemeral JIT config",
		"runner_name", runnerName,
		"org", b.cfg.org,
		"repo", b.cfg.repo,
		"runner_group_id", b.cfg.runnerGroupID,
	)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(jitResponse{
		EncodedJITConfig: ghJIT.EncodedJITConfig,
		RunnerName:       runnerName,
	})
}

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))

	cfg, err := loadConfig()
	if err != nil {
		logger.Error("configuration error", "error", err)
		os.Exit(1)
	}

	key, err := loadRSAPrivateKey(cfg.privateKeyPath)
	if err != nil {
		logger.Error("private key load error", "error", err)
		os.Exit(1)
	}

	b := &broker{
		cfg:        cfg,
		httpClient: newGitHubHTTPClient(),
		logger:     logger,
		privateKey: key,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", b.handleHealthz)
	mux.HandleFunc("/jit-config", b.handleJITConfig)

	srv := &http.Server{
		Addr:              ":" + cfg.port,
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	go func() {
		logger.Info("starting JIT broker", "port", cfg.port, "org", cfg.org, "repo", cfg.repo)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server error", "error", err)
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down JIT broker")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}

// [END cloudrun_github_jit_broker_main]
