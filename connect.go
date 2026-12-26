package kiwikv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// ConnectRequest is what to show your person: they open URL and check Code.
type ConnectRequest struct {
	Code string
	URL  string
	// ExpiresIn is how long the code works.
	ExpiresIn time.Duration
}

// Connected is an approved key, and a client that uses it.
type Connected struct {
	Client    *Client `json:"-"`
	APIKey    string
	KeyID     string
	Namespace string
	ReadOnly  bool
}

// Connect is for an AI agent or script without a key: it asks for one with an
// approve link. onCode gets the link to show your person, and Connect answers
// once they approve. It fails if they deny, if the code expires, or when ctx ends.
// name is what your person sees; it may be empty.
func Connect(ctx context.Context, name string, onCode func(ConnectRequest) error, opts ...Option) (*Connected, error) {
	c := build("", opts)
	post := func(path string, payload map[string]string) (*http.Response, []byte, error) {
		body, err := json.Marshal(payload)
		if err != nil {
			return nil, nil, err
		}
		return c.call(ctx, http.MethodPost, path, bytes.NewReader(body), int64(len(body)), http.Header{"Content-Type": {"application/json"}})
	}

	ask := map[string]string{}
	if name != "" {
		ask["name"] = name
	}
	_, data, err := post("/agent/connect", ask)
	if err != nil {
		return nil, err
	}
	var start struct {
		Code, URL, Token    string
		ExpiresIn, Interval int
	}
	if err := json.Unmarshal(data, &start); err != nil {
		return nil, err
	}
	lasts := time.Duration(start.ExpiresIn) * time.Second
	if err := onCode(ConnectRequest{start.Code, start.URL, lasts}); err != nil {
		return nil, err
	}

	wait := time.Duration(start.Interval) * time.Second
	deadline := time.Now().Add(lasts + time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		res, data, err := post("/agent/token", map[string]string{"token": start.Token})
		if errors.Is(err, ErrRateLimited) {
			wait += time.Second
			continue
		}
		if err != nil {
			return nil, err
		}
		if res.StatusCode != http.StatusOK {
			continue // not approved yet
		}
		out := &Connected{}
		if err := json.Unmarshal(data, out); err != nil {
			return nil, err
		}
		out.Client, err = New(out.APIKey, opts...)
		return out, err
	}
	return nil, &Error{Status: http.StatusGone, Message: "the approve code expired"}
}
