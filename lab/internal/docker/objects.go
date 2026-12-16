// This file covers engine info, images, networks and volumes. Images are
// only pulled and inspected, never removed, retagged or pruned.

package docker

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Info is the part of GET /info the lab records with each run.
type Info struct {
	NCPU            int
	MemTotal        int64
	ServerVersion   string
	KernelVersion   string
	OperatingSystem string
	Architecture    string
	Name            string
}

// Info returns the engine's host description.
func (c *Client) Info(ctx context.Context) (Info, error) {
	var info Info
	err := c.getJSON(ctx, "/info", nil, &info)
	return info, err
}

// splitRef splits an image reference into the fromImage and tag (or digest)
// parameters of POST /images/create. A reference without either gets tag
// "latest", as the docker CLI does.
func splitRef(ref string) (image, tag string) {
	if i := strings.LastIndex(ref, "@"); i >= 0 {
		return ref[:i], ref[i+1:]
	}
	slash := strings.LastIndex(ref, "/")
	if i := strings.LastIndex(ref, ":"); i > slash {
		return ref[:i], ref[i+1:]
	}
	return ref, "latest"
}

// Pull pulls ref and drains the progress stream. The engine reports pull
// failures inside the stream with a 200 status, so the first "error" field
// found is returned as the error.
func (c *Client) Pull(ctx context.Context, ref string) error {
	image, tag := splitRef(ref)
	q := url.Values{"fromImage": {image}, "tag": {tag}}
	resp, err := c.do(ctx, http.MethodPost, "/images/create", q, nil, "")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(bufio.NewReader(resp.Body))
	for {
		var msg struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := dec.Decode(&msg); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("docker: pulling %s: %w", ref, err)
		}
		if msg.Error != "" {
			return fmt.Errorf("docker: pulling %s: %s", ref, msg.Error)
		}
		if msg.ErrorDetail.Message != "" {
			return fmt.Errorf("docker: pulling %s: %s", ref, msg.ErrorDetail.Message)
		}
	}
}

// Image is the part of an image inspection the lab records.
type Image struct {
	ID          string `json:"Id"`
	RepoDigests []string
}

// ImageInspect returns the ID and digests of a local image. Each "/"-separated
// part of ref is path-escaped; ":" and "@" stay as the engine expects them.
func (c *Client) ImageInspect(ctx context.Context, ref string) (Image, error) {
	var img Image
	segs := strings.Split(ref, "/")
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return img, fmt.Errorf("docker: bad image reference %q", ref)
		}
		segs[i] = url.PathEscape(seg)
	}
	err := c.getJSON(ctx, "/images/"+strings.Join(segs, "/")+"/json", nil, &img)
	return img, err
}

// CreateNetwork creates a bridge network and returns its ID. labels must
// carry distcache-lab=1; nil means Labels("").
func (c *Client) CreateNetwork(ctx context.Context, name string, labels map[string]string) (string, error) {
	labels, err := createLabels(labels)
	if err != nil {
		return "", err
	}
	in := struct {
		Name           string
		Driver         string
		CheckDuplicate bool
		Labels         map[string]string
	}{name, "bridge", true, labels}
	var out struct {
		ID string `json:"Id"`
	}
	if err := c.call(ctx, http.MethodPost, "/networks/create", nil, in, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// networkLabels inspects a network and returns its labels.
func (c *Client) networkLabels(ctx context.Context, id string) (map[string]string, error) {
	var n struct {
		Labels map[string]string
	}
	err := c.getJSON(ctx, "/networks/"+url.PathEscape(id), nil, &n)
	return n.Labels, err
}

// RemoveNetwork removes a network after checking it carries the lab label;
// an unlabelled network is left alone and ErrNotLabelled returned.
func (c *Client) RemoveNetwork(ctx context.Context, id string) error {
	labels, err := c.networkLabels(ctx, id)
	if err != nil {
		return err
	}
	if err := requireLabel(labels); err != nil {
		return err
	}
	return c.call(ctx, http.MethodDelete, "/networks/"+url.PathEscape(id), nil, nil, nil)
}

// ListNetworks returns the networks labelled distcache-lab=1.
func (c *Client) ListNetworks(ctx context.Context) ([]Object, error) {
	var raw []struct {
		ID     string `json:"Id"`
		Name   string
		Labels map[string]string
	}
	q := url.Values{"filters": {labelFilters(nil)}}
	if err := c.getJSON(ctx, "/networks", q, &raw); err != nil {
		return nil, err
	}
	out := make([]Object, 0, len(raw))
	for _, n := range raw {
		out = append(out, Object{ID: n.ID, Name: n.Name, Labels: n.Labels})
	}
	return out, nil
}

// CreateVolume creates a named volume. labels must carry distcache-lab=1;
// nil means Labels(""). The engine answers success when a volume of that
// name already exists, so the answer's labels are checked too: an existing
// volume that is not the lab's gives ErrNotLabelled.
func (c *Client) CreateVolume(ctx context.Context, name string, labels map[string]string) error {
	labels, err := createLabels(labels)
	if err != nil {
		return err
	}
	in := struct {
		Name   string
		Labels map[string]string
	}{name, labels}
	var out struct {
		Labels map[string]string
	}
	if err := c.call(ctx, http.MethodPost, "/volumes/create", nil, in, &out); err != nil {
		return err
	}
	return requireLabel(out.Labels)
}

// VolumeExists reports whether a volume named name exists. An existing
// volume without the lab label reports true with ErrNotLabelled, so a caller
// never mounts a volume it did not make.
func (c *Client) VolumeExists(ctx context.Context, name string) (bool, error) {
	var v struct {
		Labels map[string]string
	}
	err := c.getJSON(ctx, "/volumes/"+url.PathEscape(name), nil, &v)
	if IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, requireLabel(v.Labels)
}
