package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"time"

	"mrinspect/internal/config"
	"mrinspect/internal/logger"
)

const maxNoteListPages = 20

type RetryConfig struct {
	Attempts   int
	DelayMs    int
	MaxDelayMs int
	TimeoutMs  int
}

type Client struct {
	httpClient *http.Client
	token      string
	apiBase    string
	retry      RetryConfig
	log        *logger.Logger

	// maxResponseBytes caps the bytes read from one MR details or changes
	// response; zero means unbounded.
	maxResponseBytes int64
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithMaxResponseBytes caps the bytes read from one response of the JSON
// calls (MR details, changes, compare, ...). A response over the cap fails
// with ErrResponseTooLarge after at most maxBytes+1 bytes were read. Zero or
// less leaves the client unbounded, which is the default.
func WithMaxResponseBytes(maxBytes int64) ClientOption {
	return func(c *Client) { c.maxResponseBytes = max(maxBytes, 0) }
}

func NewClient(cfg config.Config, log *logger.Logger, opts ...ClientOption) *Client {
	c := &Client{
		httpClient: &http.Client{
			Timeout:       time.Duration(cfg.API.TimeoutMs) * time.Millisecond,
			CheckRedirect: RedirectPolicy,
		},
		token:   cfg.GitLabToken,
		apiBase: cfg.GitLabAPIBase,
		retry: RetryConfig{
			Attempts:   cfg.API.RetryAttempts,
			DelayMs:    cfg.API.RetryDelayMs,
			MaxDelayMs: cfg.API.MaxRetryDelayMs,
			TimeoutMs:  cfg.API.TimeoutMs,
		},
		log: log,
	}
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// CurrentUser returns the user associated with the configured token.
func (c *Client) CurrentUser(ctx context.Context) (Author, error) {
	var author Author
	if err := c.getJSON(ctx, "/user", &author); err != nil {
		return Author{}, fmt.Errorf("CurrentUser: %w", err)
	}
	return author, nil
}

func (c *Client) GetMergeRequest(ctx context.Context, projectID, mrIID string) (MergeRequest, error) {
	path := fmt.Sprintf("/projects/%s/merge_requests/%s", projectID, mrIID)
	var mr MergeRequest
	if err := c.getJSON(ctx, path, &mr); err != nil {
		return MergeRequest{}, fmt.Errorf("GetMergeRequest: %w", err)
	}
	return mr, nil
}

func (c *Client) GetMRChanges(ctx context.Context, projectID, mrIID string) (MRChangesResponse, error) {
	// access_raw_diffs reads diffs through Gitaly, avoiding the DB-backed diff
	// limits that blank out a file's diff on large merge requests.
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/changes?access_raw_diffs=true", projectID, mrIID)
	var resp MRChangesResponse
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return MRChangesResponse{}, fmt.Errorf("GetMRChanges: %w", err)
	}
	if resp.Overflow {
		c.log.Warn("gitlab reported diff overflow; some file diffs may be unavailable",
			"projectID", projectID, "mrIID", mrIID)
	}
	return resp, nil
}

// GetMergeBase returns the SHA of the best common ancestor of refs a and b.
func (c *Client) GetMergeBase(ctx context.Context, projectID, a, b string) (string, error) {
	query := url.Values{}
	query.Add("refs[]", a)
	query.Add("refs[]", b)
	path := fmt.Sprintf("/projects/%s/repository/merge_base?%s", projectID, query.Encode())
	var resp struct {
		ID string `json:"id"`
	}
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return "", fmt.Errorf("GetMergeBase: %w", err)
	}
	mergeBase := resp.ID
	if mergeBase == "" {
		return "", errors.New("GetMergeBase: empty merge base id")
	}
	return mergeBase, nil
}

// Compare returns the straight diff between from and to.
func (c *Client) Compare(ctx context.Context, projectID, from, to string) (CompareResponse, error) {
	query := url.Values{}
	query.Set("from", from)
	query.Set("to", to)
	query.Set("straight", "true")
	path := fmt.Sprintf("/projects/%s/repository/compare?%s", projectID, query.Encode())
	var resp CompareResponse
	if err := c.getJSON(ctx, path, &resp); err != nil {
		return CompareResponse{}, fmt.Errorf("Compare: %w", err)
	}
	return resp, nil
}

func (c *Client) PostNote(ctx context.Context, projectID, mrIID, body string) (Note, error) {
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes", projectID, mrIID)
	payload := map[string]string{"body": body}
	var note Note
	if err := c.postJSON(ctx, path, payload, &note); err != nil {
		return Note{}, fmt.Errorf("PostNote: %w", err)
	}
	return note, nil
}

func (c *Client) ListNotes(ctx context.Context, projectID, mrIID string) ([]Note, error) {
	return c.listNotes(ctx, projectID, mrIID, 0)
}

// listNotes paginates the notes endpoint. A maxBytes above zero caps the
// cumulative response bytes read; zero means unbounded.
func (c *Client) listNotes(ctx context.Context, projectID, mrIID string, maxBytes int64) ([]Note, error) {
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes", projectID, mrIID)
	var notes []Note
	nextPage := ""
	var readBytes int64

	for pageCount := 1; ; pageCount++ {
		requestPath := path + "?per_page=100"
		if nextPage != "" {
			requestPath += "&page=" + url.QueryEscape(nextPage)
		}

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+requestPath, nil)
		if err != nil {
			return nil, fmt.Errorf("ListNotes: %w", err)
		}
		req.Header.Set("PRIVATE-TOKEN", c.token)
		req.Header.Set("Content-Type", "application/json")

		resp, err := c.doWithRetry(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("ListNotes: %w", err)
		}
		var body io.Reader = resp.Body
		if maxBytes > 0 {
			// Read one byte past the remaining budget so overflow is detectable
			// without buffering the rest of the response.
			body = io.LimitReader(resp.Body, maxBytes-readBytes+1)
		}
		data, readErr := io.ReadAll(body)
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("ListNotes: %w", RequestError{Err: readErr})
		}
		readBytes += int64(len(data))
		if maxBytes > 0 && readBytes > maxBytes {
			return nil, fmt.Errorf("ListNotes: %w", ErrNotesTooLarge)
		}
		if resp.StatusCode >= 400 {
			return nil, fmt.Errorf("ListNotes: %w", newStatusError(resp.StatusCode, data))
		}

		var page []Note
		if err := json.Unmarshal(data, &page); err != nil {
			return nil, fmt.Errorf("ListNotes: %w", RequestError{Err: err})
		}
		notes = append(notes, page...)
		nextPage = resp.Header.Get("X-Next-Page")
		if nextPage == "" {
			return notes, nil
		}
		if pageCount >= maxNoteListPages {
			return nil, fmt.Errorf("ListNotes: %w", RequestError{
				Err: fmt.Errorf("page cap of %d exceeded for endpoint %s", maxNoteListPages, path),
			})
		}
	}
}

func (c *Client) UpdateNote(ctx context.Context, projectID, mrIID string, noteID int, body string) (Note, error) {
	path := fmt.Sprintf("/projects/%s/merge_requests/%s/notes/%d", projectID, mrIID, noteID)
	payload := map[string]string{"body": body}
	var note Note
	if err := c.putJSON(ctx, path, payload, &note); err != nil {
		return Note{}, fmt.Errorf("UpdateNote: %w", err)
	}
	return note, nil
}

func (c *Client) HealthCheck(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+"/version", nil)
	if err != nil {
		return false
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK
}

func (c *Client) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.apiBase+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.doWithRetry(ctx, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	return decodeResponse(resp, out, c.maxResponseBytes)
}

func (c *Client) postJSON(ctx context.Context, path string, payload, out any) error {
	return c.writeJSON(ctx, http.MethodPost, path, payload, out)
}

func (c *Client) putJSON(ctx context.Context, path string, payload, out any) error {
	return c.writeJSON(ctx, http.MethodPut, path, payload, out)
}

func (c *Client) writeJSON(ctx context.Context, method, path string, payload, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.apiBase+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("PRIVATE-TOKEN", c.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.doWithRetry(ctx, req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()

	return decodeResponse(resp, out, c.maxResponseBytes)
}

func (c *Client) doWithRetry(ctx context.Context, req *http.Request) (*http.Response, error) {
	var (
		resp *http.Response
		err  error

		lastStatus int
	)
	for attempt := 0; attempt <= c.retry.Attempts; attempt++ {
		if attempt > 0 {
			delay := time.Duration(math.Min(
				float64(c.retry.DelayMs)*math.Pow(2, float64(attempt-1)),
				float64(c.retry.MaxDelayMs),
			)) * time.Millisecond

			select {
			case <-ctx.Done():
				return nil, RequestError{Err: ctx.Err()}
			case <-time.After(delay):
			}

			// Re-create the body reader for request retries.
			if req.GetBody != nil {
				req.Body, _ = req.GetBody()
			}
		}

		start := time.Now()
		resp, err = c.httpClient.Do(req)
		dur := time.Since(start).Milliseconds()

		if err != nil {
			c.log.LogAPICall("gitlab", req.URL.Path, dur, false, err)
			continue
		}

		if resp.StatusCode < 500 {
			c.log.LogAPICall("gitlab", req.URL.Path, dur, resp.StatusCode < 400, nil)
			return resp, nil
		}

		// 5xx — retry
		lastStatus = resp.StatusCode
		_ = resp.Body.Close()
		c.log.LogAPICall("gitlab", req.URL.Path, dur, false,
			fmt.Errorf("status %d", resp.StatusCode))
	}
	if err != nil {
		return nil, RequestError{Err: err}
	}
	return nil, StatusError{
		Status: lastStatus,
		msg:    fmt.Sprintf("gitlab: exceeded retry attempts for %s", req.URL.Path),
	}
}

// decodeResponse reads resp's body (at most maxBytes when above zero) and
// decodes it into out, closing the body.
func decodeResponse(resp *http.Response, out any, maxBytes int64) error {
	defer func() { _ = resp.Body.Close() }()

	var body io.Reader = resp.Body
	if maxBytes > 0 {
		// One byte past the limit makes overflow detectable without reading on.
		body = io.LimitReader(resp.Body, maxBytes+1)
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return RequestError{Err: err}
	}
	if resp.StatusCode >= 400 {
		return newStatusError(resp.StatusCode, data)
	}
	if maxBytes > 0 && int64(len(data)) > maxBytes {
		return ErrResponseTooLarge
	}
	if err := json.Unmarshal(data, out); err != nil {
		return RequestError{Err: err}
	}
	return nil
}

// StatusError is returned when GitLab answers with an HTTP status of 400 or above.
type StatusError struct {
	Status int
	msg    string
}

func newStatusError(status int, body []byte) StatusError {
	return StatusError{Status: status, msg: fmt.Sprintf("gitlab API error %d: %s", status, string(body))}
}

func (e StatusError) Error() string { return e.msg }

// RequestError is returned when no usable HTTP response was obtained.
type RequestError struct {
	Err error
}

func (e RequestError) Error() string { return e.Err.Error() }

func (e RequestError) Unwrap() error { return e.Err }

// ErrNotesTooLarge is returned when a bounded note listing exceeds its byte limit.
var ErrNotesTooLarge = errors.New("gitlab: note responses exceed size limit")

// ListNotesBounded lists notes like ListNotes but stops once the cumulative
// response bytes exceed maxBytes.
func (c *Client) ListNotesBounded(ctx context.Context, projectID, mrIID string, maxBytes int64) ([]Note, error) {
	if maxBytes <= 0 {
		return nil, fmt.Errorf("ListNotes: %w", ErrNotesTooLarge)
	}
	return c.listNotes(ctx, projectID, mrIID, maxBytes)
}

// ErrResponseTooLarge is returned when a response exceeds the client's
// per-response byte limit (WithMaxResponseBytes).
var ErrResponseTooLarge = errors.New("gitlab: response exceeds size limit")
