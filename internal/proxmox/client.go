package proxmox

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Client is a read-only Proxmox VE API client using an API token.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// NewClient creates a client. caFile is optional; when empty, system roots are
// used. tokenFile must contain "user@realm!tokenid=secret" (or the id and
// secret on two lines).
func NewClient(endpoint, tokenFile, caFile string) (*Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid proxmox endpoint %q", endpoint)
	}
	token, err := readTokenFile(tokenFile)
	if err != nil {
		return nil, err
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("ca_file %q contains no certificates", caFile)
		}
		tlsConfig.RootCAs = pool
	}
	transport := &http.Transport{
		TLSClientConfig:     tlsConfig,
		Proxy:               http.ProxyFromEnvironment,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     30 * time.Second,
	}
	baseURL := strings.TrimRight(endpoint, "/")
	if !strings.HasSuffix(baseURL, "/api2/json") {
		baseURL += "/api2/json"
	}
	return &Client{
		baseURL: baseURL,
		token:   token,
		http:    &http.Client{Transport: transport, Timeout: 15 * time.Second},
	}, nil
}

func readTokenFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read token_file: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return "", fmt.Errorf("token_file %q is empty", path)
	}
	if len(lines) >= 2 && !strings.Contains(lines[0], "=") {
		return strings.TrimSpace(lines[0]) + "=" + strings.TrimSpace(lines[1]), nil
	}
	return strings.TrimSpace(lines[0]), nil
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+c.token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("proxmox GET %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	if out == nil {
		return nil
	}
	// Proxmox API responses wrap the payload in {"data": ...}. Also accept a
	// raw payload for simple fixtures and non-standard proxies.
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &envelope); err == nil {
			if data, ok := envelope["data"]; ok {
				trimmed = data
			}
		}
	}
	if err := json.Unmarshal(trimmed, out); err != nil {
		return fmt.Errorf("proxmox GET %s: decode: %w", path, err)
	}
	return nil
}

// ClusterResource is the subset of /cluster/resources?type=vm.
type ClusterResource struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	VMID     int    `json:"vmid"`
	Node     string `json:"node"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Tags     string `json:"tags"`
	Template int    `json:"template"`
}

// ClusterResources returns cluster VM resources.
func (c *Client) ClusterResources(ctx context.Context) ([]ClusterResource, error) {
	var out []ClusterResource
	if err := c.getJSON(ctx, "/cluster/resources?type=vm", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// NodeVMs returns the local VM list entries for node.
func (c *Client) NodeVMs(ctx context.Context, node string) ([]ClusterResource, error) {
	var out []ClusterResource
	if err := c.getJSON(ctx, "/nodes/"+url.PathEscape(node)+"/qemu", &out); err != nil {
		return nil, err
	}
	return out, nil
}

// VMConfig fetches the current config (current=1).
func (c *Client) VMConfig(ctx context.Context, node string, vmid int) (map[string]any, error) {
	var out map[string]any
	path := "/nodes/" + url.PathEscape(node) + "/qemu/" + strconv.Itoa(vmid) + "/config?current=1"
	if err := c.getJSON(ctx, path, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// VMStatus fetches runtime status.
func (c *Client) VMStatus(ctx context.Context, node string, vmid int) (Status, error) {
	var out Status
	path := "/nodes/" + url.PathEscape(node) + "/qemu/" + strconv.Itoa(vmid) + "/status/current"
	if err := c.getJSON(ctx, path, &out); err != nil {
		return Status{}, err
	}
	return out, nil
}
