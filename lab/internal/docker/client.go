// Package docker is a small Docker Engine API client over the engine's unix
// socket. It covers what the lab needs (images, networks, volumes,
// containers, exec, logs, archives, stats) and enforces the lab's safety
// rule: everything it creates carries the label distcache-lab=1, every list
// filters on that label, and every call that stops, removes, starts or runs
// something in an existing object inspects it first and returns
// ErrNotLabelled when the label is missing. It never removes, retags or
// prunes an image.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Label keys put on every object the lab creates.
const (
	// LabelKey marks an object as the lab's; its value is always "1".
	LabelKey = "distcache-lab"
	// LabelRun names the run a run-scoped object belongs to.
	LabelRun = "distcache-lab.run"
)

// labelFilter is the list filter that selects the lab's objects.
const labelFilter = LabelKey + "=1"

// API versions the client negotiates between.
const (
	// MaxAPIVersion is the newest Engine API version the client speaks.
	MaxAPIVersion = "1.47"
	// MinAPIVersion is the oldest Engine API version the client accepts.
	MinAPIVersion = "1.41"
)

// ErrNotLabelled is returned by any call that would act on an existing
// object without the distcache-lab=1 label, and by create calls given labels
// without it.
var ErrNotLabelled = errors.New("docker: object is not labelled distcache-lab=1")

// Labels returns the labels for a new lab object: distcache-lab=1, plus
// distcache-lab.run=runID when runID is not empty.
func Labels(runID string) map[string]string {
	l := map[string]string{LabelKey: "1"}
	if runID != "" {
		l[LabelRun] = runID
	}
	return l
}

// requireLabel returns ErrNotLabelled unless labels has distcache-lab=1. It
// is the one guard every destructive call goes through.
func requireLabel(labels map[string]string) error {
	if labels[LabelKey] != "1" {
		return ErrNotLabelled
	}
	return nil
}

// createLabels returns the labels to create an object with: Labels("") when
// none are given, else the given ones, which must carry the lab label.
func createLabels(labels map[string]string) (map[string]string, error) {
	if len(labels) == 0 {
		return Labels(""), nil
	}
	if err := requireLabel(labels); err != nil {
		return nil, err
	}
	return labels, nil
}

// APIError is a non-2xx answer from the engine.
type APIError struct {
	// Status is the HTTP status code.
	Status int
	// Message is the engine's "message" field, or the raw body.
	Message string
}

// Error implements error.
func (e *APIError) Error() string {
	return fmt.Sprintf("docker: %d %s", e.Status, e.Message)
}

// IsNotFound reports whether err is an APIError with status 404.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

// IsConflict reports whether err is an APIError with status 409, which the
// engine returns for a name already in use.
func IsConflict(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Status == http.StatusConflict
}

// Client talks to one Docker engine. Call Negotiate before anything else;
// until then requests go to unversioned paths.
type Client struct {
	socket  string
	hc      *http.Client
	version string
}

// New returns a client for the engine listening on the unix socket path.
// It does not connect until the first call.
func New(socket string) *Client {
	return &Client{
		socket: socket,
		hc: &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		}},
	}
}

// Version returns the negotiated API version, or "" before Negotiate.
func (c *Client) Version() string { return c.version }

// Negotiate asks the engine for its API versions and picks the newest both
// sides speak: min(engine's ApiVersion, MaxAPIVersion), raised to the
// engine's MinAPIVersion if that is higher. A result older than
// MinAPIVersion is an error. All later calls are prefixed /v<version>.
func (c *Client) Negotiate(ctx context.Context) (string, error) {
	var v struct {
		APIVersion    string `json:"ApiVersion"`
		MinAPIVersion string `json:"MinAPIVersion"`
	}
	if err := c.getJSON(ctx, "/version", nil, &v); err != nil {
		return "", err
	}
	if v.APIVersion == "" {
		return "", errors.New("docker: /version has no ApiVersion")
	}
	picked := v.APIVersion
	if versionLess(MaxAPIVersion, picked) {
		picked = MaxAPIVersion
	}
	if v.MinAPIVersion != "" && versionLess(picked, v.MinAPIVersion) {
		picked = v.MinAPIVersion
	}
	if versionLess(picked, MinAPIVersion) {
		return "", fmt.Errorf("docker API %s is older than %s", picked, MinAPIVersion)
	}
	c.version = picked
	return picked, nil
}

// versionLess reports whether API version a ("major.minor") is older than b.
// Unparsable parts count as 0.
func versionLess(a, b string) bool {
	am, an := splitVersion(a)
	bm, bn := splitVersion(b)
	if am != bm {
		return am < bm
	}
	return an < bn
}

// splitVersion splits "1.47" into 1 and 47.
func splitVersion(v string) (int, int) {
	major, minor, _ := strings.Cut(v, ".")
	ma, _ := strconv.Atoi(major)
	mi, _ := strconv.Atoi(minor)
	return ma, mi
}

// do sends one request and returns the response when its status is 2xx (or
// 304, which the engine uses for "already started/stopped"). Any other
// status is read into an *APIError and the body closed. Transport errors
// name the socket.
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	u := "http://docker"
	if c.version != "" {
		u += "/v" + c.version
	}
	u += path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker: %s: %w", c.socket, err)
	}
	if (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == http.StatusNotModified {
		return resp, nil
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var m struct {
		Message string `json:"message"`
	}
	msg := strings.TrimSpace(string(raw))
	if json.Unmarshal(raw, &m) == nil && m.Message != "" {
		msg = m.Message
	}
	return nil, &APIError{Status: resp.StatusCode, Message: msg}
}

// call sends a request with an optional JSON body and decodes a JSON answer
// into out when out is not nil.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	ct := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
		ct = "application/json"
	}
	resp, err := c.do(ctx, method, path, query, body, ct)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil || resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusNoContent {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("docker: %s %s: decoding answer: %w", method, path, err)
	}
	return nil
}

// getJSON is call with GET and no body.
func (c *Client) getJSON(ctx context.Context, path string, query url.Values, out any) error {
	return c.call(ctx, http.MethodGet, path, query, nil, out)
}

// labelFilters returns the "filters" query value for a list call: the lab
// label plus every extra filter, encoded as the engine expects
// ({"label":["distcache-lab=1", ...]}).
func labelFilters(extra map[string]string) string {
	f := map[string][]string{"label": {labelFilter}}
	for k, v := range extra {
		if k == "label" && v == labelFilter {
			continue
		}
		f[k] = append(f[k], v)
	}
	b, _ := json.Marshal(f)
	return string(b)
}

// Object is a listed container or network.
type Object struct {
	ID     string
	Name   string
	Labels map[string]string
}
