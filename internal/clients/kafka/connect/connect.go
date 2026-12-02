/*
Copyright 2026 The Crossplane Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// Package connect is a minimal client for the Kafka Connect REST API.
package connect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/crossplane-contrib/provider-kafka/internal/clients/kafka"
)

// Connector state actions, used as the last path segment of
// PUT /connectors/{name}/{action}.
const (
	ActionPause  = "pause"
	ActionResume = "resume"
	ActionStop   = "stop"
)

const (
	errMissingConnect = "provider config has no connect block with a url"

	maxBodyBytes = 1 << 20
)

// errNotFound marks a 404 that Kafka Connect itself returned. A 404 from a proxy or ingress in front of Connect,
// for example after connect.url changes, is a plain error, so Observe and Delete never report a connector
// that still runs as gone.
var errNotFound = errors.New("not found")

// Client talks to one Kafka Connect cluster.
type Client struct {
	http       *http.Client
	base       string
	user, pass string
}

// Status is the response of GET /connectors/{name}/status.
type Status struct {
	Connector struct {
		State    string `json:"state"`
		WorkerID string `json:"worker_id"`
	} `json:"connector"`
	Tasks []TaskStatus `json:"tasks"`
}

// TaskStatus is the state of one connector task.
type TaskStatus struct {
	ID       int32  `json:"id"`
	State    string `json:"state"`
	WorkerID string `json:"worker_id"`
}

// New builds a Client from the connect block of the provider config.
func New(ctx context.Context, c *kafka.Connect, kube client.Client) (*Client, error) {
	if c == nil || c.URL == "" {
		return nil, errors.New(errMissingConnect)
	}
	tc, err := kafka.NewTLSConfig(ctx, c.TLS, kube)
	if err != nil {
		return nil, err
	}
	cl := &Client{
		base: strings.TrimSuffix(c.URL, "/"),
		// No client timeout: the reconcile context deadline bounds each request,
		// so a slow config validation can use the whole reconcile budget.
		http: &http.Client{
			Transport: &http.Transport{TLSClientConfig: tc, Proxy: http.ProxyFromEnvironment},
		},
	}
	if c.BasicAuth != nil {
		cl.user, cl.pass = c.BasicAuth.Username, c.BasicAuth.Password
	}
	return cl, nil
}

// GetConfig returns the stored connector config. exists is false when the
// connector does not exist.
func (c *Client) GetConfig(ctx context.Context, name string) (cfg map[string]string, exists bool, err error) {
	err = c.do(ctx, http.MethodGet, connectorPath(name, "config"), nil, &cfg)
	if errors.Is(err, errNotFound) {
		return nil, false, c.confirmAbsent(ctx, name, err)
	}
	if err != nil {
		return nil, false, err
	}
	return cfg, true, nil
}

// PutConfig creates the connector or replaces its config.
func (c *Client) PutConfig(ctx context.Context, name string, cfg map[string]string) error {
	return c.do(ctx, http.MethodPut, connectorPath(name, "config"), cfg, nil)
}

// GetStatus returns the connector and task states. It returns nil when
// Kafka Connect has not written a status yet, which happens right after the
// connector is created.
func (c *Client) GetStatus(ctx context.Context, name string) (*Status, error) {
	st := &Status{}
	err := c.do(ctx, http.MethodGet, connectorPath(name, "status"), nil, st)
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return st, nil
}

// SetState pauses, resumes or stops the connector. action is one of
// ActionPause, ActionResume or ActionStop.
func (c *Client) SetState(ctx context.Context, name, action string) error {
	return c.do(ctx, http.MethodPut, connectorPath(name, action), nil, nil)
}

// Delete deletes the connector. A connector that does not exist is not an error.
func (c *Client) Delete(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, connectorPath(name, ""), nil, nil)
	if errors.Is(err, errNotFound) {
		return c.confirmAbsent(ctx, name, err)
	}
	return err
}

// confirmAbsent returns nil when GET /connectors succeeds and does not list name, which shows connect.url
// reaches the Connect API, and an error otherwise. Connect answers an unknown route, such as a wrong path
// prefix, with the same 404 body as a missing connector, and a missing connector lets Crossplane remove
// the finalizer. The provider's credentials therefore need access to GET /connectors.
func (c *Client) confirmAbsent(ctx context.Context, name string, notFound error) error {
	var names []string
	if err := c.do(ctx, http.MethodGet, "/connectors", nil, &names); err != nil {
		return fmt.Errorf("%w, and cannot list connectors to confirm connect.url: %w", notFound, err)
	}
	if slices.Contains(names, name) {
		return fmt.Errorf("%w, but GET /connectors lists the connector", notFound)
	}
	return nil
}

// Close releases idle connections.
func (c *Client) Close() {
	c.http.CloseIdleConnections()
}

func connectorPath(name, sub string) string {
	p := "/connectors/" + url.PathEscape(name)
	if sub != "" {
		p += "/" + sub
	}
	return p
}

// do sends a request with an optional JSON body and decodes a 2xx response into out when out is non-nil.
// A 404 whose body is a Kafka Connect error wraps errNotFound.
// Request bodies never appear in errors because connector configs can hold secrets.
// The error message Kafka Connect returns does appear, and a validation error can quote the config value it rejects.
func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	req, err := c.newRequest(ctx, method, path, in)
	if err != nil {
		return err
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close() //nolint:errcheck // read-only body

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return fmt.Errorf("%s %s: cannot read response: %w", method, path, err)
	}

	if resp.StatusCode == http.StatusNotFound && isConnectError(resp.StatusCode, data) {
		return fmt.Errorf("%s %s: %w: %s", method, path, errNotFound, errorMessage(resp.StatusCode, data))
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("%s %s: %d: %s", method, path, resp.StatusCode, errorMessage(resp.StatusCode, data))
	}

	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: cannot decode response: %w", method, path, err)
		}
	}
	return nil
}

func (c *Client) newRequest(ctx context.Context, method, path string, in any) (*http.Request, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("cannot encode request: %w", err)
		}
		body = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, fmt.Errorf("cannot build request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	return req, nil
}

// errorMessage extracts the message field of a Connect error response.
func errorMessage(code int, data []byte) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &e) == nil && e.Message != "" {
		return e.Message
	}
	return http.StatusText(code)
}

// isConnectError reports whether data is a Kafka Connect error body for status code.
// Connect sets error_code to the HTTP status; proxies send HTML or their own JSON.
func isConnectError(code int, data []byte) bool {
	var e struct {
		ErrorCode int `json:"error_code"`
	}
	return json.Unmarshal(data, &e) == nil && e.ErrorCode == code
}
