package topolab

// Downloads through the link route, with a per-call fallback to the old routes.
//
// POST /v1/dataset/{table}/exports answers 200 with a short-lived signed URL to
// a ready file, or 202 while the file is being prepared. The link is a URL on
// the API itself, fetched with a new http.Client and the same X-API-Key header,
// and only when the link's origin equals the base URL's origin: a link to any
// other host, or a redirect to one, never gets the key. A refused link comes
// back as an *Error whose Code is LINK_WRONG_CALLER, LINK_NOT_CHARGED,
// LINK_NOT_FOUND or LINK_EXPIRED.
//
// A server without the link route answers it with 404 (or 405). The call then
// goes to the old route (GET .../files/{format} or
// GET .../archives/{month}/{format}) with today's behaviour and retries.
// Nothing is remembered between calls, so a program keeps working while
// servers gain or lose the route. Every other error (402, 403, 5xx, ...) is
// returned.
//
// A 200 also names the build's documents (its columns.json and each notice
// file). A plain file (bundle "file") gets them beside it, fetched the same
// way: path+".columns.json" and path+".notices/<name>". A zip holds them.

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// linkFallbackStatus holds the link route answers that mean "this server has no
// link route".
var linkFallbackStatus = map[int]bool{http.StatusNotFound: true, http.StatusMethodNotAllowed: true}

const (
	// defaultPollWait is the wait between polls when the server names none.
	defaultPollWait = 5 * time.Second
	// minPollWait is the shortest wait between polls, whatever the server says.
	minPollWait = time.Second
	// maxLinkWait is how long one call waits for a file that is being
	// prepared. The build keeps going on the server, so a later call finds the
	// file ready.
	maxLinkWait = 30 * time.Minute
)

// linkRequest is the JSON body of POST /v1/dataset/{table}/exports.
type linkRequest struct {
	Format string `json:"format"`
	Month  string `json:"month,omitempty"`
	Bundle string `json:"bundle"`
}

// linkAnswer is a 200 or 202 from the link route.
type linkAnswer struct {
	State             string         `json:"state"`
	URL               string         `json:"url"`
	Build             any            `json:"build"`
	RetryAfterSeconds *float64       `json:"retryAfterSeconds"`
	Documents         *linkDocuments `json:"documents"`

	status int
	wait   time.Duration
}

// linkDocuments are the build's documents a 200 names: signed links to its
// columns.json and to each notice file (licences and attributions the data
// needs).
type linkDocuments struct {
	Columns *string `json:"columns"`
	Notices []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"notices"`
}

// noticeName is a notice name the SDK writes: a plain file name, never a path.
var noticeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// besideFile lists the documents to write beside a plain file at path, as
// (signed link, destination) pairs: path+".columns.json" and
// path+".notices/<name>". A notice whose name is not a plain file name is
// skipped.
func (a *linkAnswer) besideFile(path string) [][2]string {
	if a.Documents == nil {
		return nil
	}
	var out [][2]string
	if a.Documents.Columns != nil && *a.Documents.Columns != "" {
		out = append(out, [2]string{*a.Documents.Columns, path + ".columns.json"})
	}
	for _, notice := range a.Documents.Notices {
		if noticeName.MatchString(notice.Name) && notice.URL != "" {
			out = append(out, [2]string{notice.URL, filepath.Join(path+".notices", notice.Name)})
		}
	}
	return out
}

// fetchViaLink writes the file the link route names to path, or the old
// route's file on a server without the link route.
func (d *Dataset) fetchViaLink(ctx context.Context, body linkRequest, fallbackPath, path string) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return &Error{Kind: KindValidation, Message: "encoding request: " + err.Error()}
	}
	started := d.t.clock()
	for {
		resp, err := d.t.doRequest(ctx, http.MethodPost, "/v1/dataset/"+d.Slug+"/exports", nil, payload)
		if err != nil {
			var apiErr *Error
			if errors.As(err, &apiErr) && linkFallbackStatus[apiErr.StatusCode] {
				return d.streamToFile(ctx, fallbackPath, path)
			}
			return err
		}
		answer, err := readLinkAnswer(resp)
		if err != nil {
			return err
		}
		if answer.status == http.StatusOK && answer.State == "ready" {
			if err := d.fetchSignedToFile(ctx, answer.URL, path); err != nil {
				return err
			}
			// A plain file gets the build's documents beside it, fetched the
			// same way; a zip holds them itself. One that cannot be fetched
			// fails the call: the notices carry the data's licences.
			if body.Bundle == "file" {
				for _, document := range answer.besideFile(path) {
					if err := d.fetchSignedToFile(ctx, document[0], document[1]); err != nil {
						return err
					}
				}
			}
			return nil
		}
		if d.t.clock().Sub(started)+answer.wait > maxLinkWait {
			return stillPreparing(answer)
		}
		if !d.t.waitPoll(ctx, answer.wait) {
			return &Error{Kind: KindConnection, Message: ctx.Err().Error()}
		}
	}
}

// readLinkAnswer decodes a 2xx from the link route and closes the body. It
// returns a ready answer (with a URL) or a preparing one (with its wait), and a
// server error for anything else.
func readLinkAnswer(resp *http.Response) (*linkAnswer, error) {
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var a linkAnswer
	if err := json.Unmarshal(data, &a); err != nil {
		return nil, unexpectedLinkAnswer(resp.StatusCode)
	}
	a.status = resp.StatusCode
	if a.status == http.StatusAccepted || a.State == "preparing" {
		secs := -1.0
		if a.RetryAfterSeconds != nil && validSeconds(*a.RetryAfterSeconds) {
			secs = *a.RetryAfterSeconds
		} else if h, ok := headerSeconds(resp.Header.Get("Retry-After")); ok {
			secs = h
		}
		a.wait = defaultPollWait
		if secs >= 0 {
			a.wait = time.Duration(secs * float64(time.Second))
		}
		if a.wait < minPollWait {
			a.wait = minPollWait
		}
		a.State = "preparing"
		return &a, nil
	}
	if a.status == http.StatusOK && a.State == "ready" && a.URL != "" {
		return &a, nil
	}
	return nil, unexpectedLinkAnswer(resp.StatusCode)
}

func unexpectedLinkAnswer(status int) *Error {
	return &Error{
		Kind:       KindServer,
		StatusCode: status,
		Code:       Code(strconv.Itoa(status)),
		Message:    "the link route answered HTTP " + strconv.Itoa(status) + " without a ready link or a preparing state",
	}
}

func stillPreparing(a *linkAnswer) *Error {
	minutes := strconv.Itoa(int(math.Round(maxLinkWait.Minutes())))
	return &Error{
		Kind:       KindServer,
		StatusCode: a.status,
		Code:       "FILE_PREPARING",
		Message: "the file is still being prepared, and the next wait would pass this call's " + minutes +
			"-minute limit; it keeps building on the server, so call again later",
		Details: map[string]any{"build": a.Build, "retryAfter": a.wait.Seconds()},
	}
}

// fetchSignedToFile streams a download link to path. The request goes through
// a new http.Client (sharing only the configured RoundTripper, so proxy and TLS
// settings still apply). It carries the User-Agent, and the API key only when
// the link's origin is the API's: the check runs again on every redirect, so
// the key never reaches another host. An answer from the API itself keeps its
// own message and code; another host's body may quote a signature and is not
// repeated.
func (d *Dataset) fetchSignedToFile(ctx context.Context, rawURL, path string) error {
	if err := ensureDir(path); err != nil {
		return err
	}
	u, err := d.t.resolve(rawURL)
	if err != nil {
		return err
	}
	// left turns true once a hop goes to another origin; from then on no hop
	// carries the key, even one that comes back to the API's origin.
	left := !d.t.sameOriginURL(u)
	client := &http.Client{
		Transport: d.t.httpClient.Transport,
		Timeout:   d.t.httpClient.Timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("stopped after 10 redirects")
			}
			if !d.t.sameOrigin(req.URL) {
				left = true
			}
			if left {
				req.Header.Del("X-API-Key")
			} else {
				req.Header.Set("X-API-Key", d.t.apiKey)
			}
			return nil
		},
	}
	resp, err := d.t.send(ctx, client, http.MethodGet, u, nil, signedLinkFailure(u), func(req *http.Request) {
		req.Header.Set("User-Agent", d.t.userAgent)
		left = !d.t.sameOrigin(req.URL) // a retry starts again from the original link
		if !left {
			req.Header.Set("X-API-Key", d.t.apiKey)
		}
	}, func(resp *http.Response) *Error {
		if !left && resp.Request != nil && d.t.sameOrigin(resp.Request.URL) {
			return d.t.errorFrom(resp)
		}
		return signedLinkError(resp)
	})
	if err != nil {
		return err
	}
	if err := writeAtomically(resp, path); err != nil {
		var apiErr *Error
		if errors.As(err, &apiErr) {
			apiErr.Message = withoutURLQueries(withoutSignedQuery(apiErr.Message, u))
		}
		return err
	}
	return nil
}

// signedLinkFailure describes an error raised before the storage host answered
// (a refused connection, a timeout, an unreadable link) without the link's
// query. The query is the link's signature: a working bearer link to the file
// for ten minutes, so it never goes into an error, which programs log. Go's
// *url.Error quotes the whole URL, so its message is rebuilt from the
// operation, the link without its query, and the cause.
func signedLinkFailure(rawURL string) func(error) string {
	return func(err error) string {
		msg := err.Error()
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			msg = urlErr.Op + " " + strconv.Quote(linkWithoutQuery(urlErr.URL)) + ": " + urlErr.Err.Error()
		}
		return withoutURLQueries(withoutSignedQuery(msg, rawURL))
	}
}

// linkWithoutQuery is a link without its query and fragment: the scheme, host
// and path, which say where a fetch failed and authorise nothing.
func linkWithoutQuery(raw string) string {
	if i := strings.IndexAny(raw, "?#"); i >= 0 {
		return raw[:i]
	}
	return raw
}

// withoutSignedQuery removes every copy of rawURL's query from msg, whatever
// text it came in.
func withoutSignedQuery(msg, rawURL string) string {
	queries := []string{}
	if _, q, ok := strings.Cut(rawURL, "?"); ok && q != "" {
		queries = append(queries, q)
		if parsed, err := url.Parse(rawURL); err == nil && parsed.RawQuery != "" && parsed.RawQuery != q {
			queries = append(queries, parsed.RawQuery)
		}
	}
	for _, q := range queries {
		msg = strings.ReplaceAll(msg, "?"+q, "")
		msg = strings.ReplaceAll(msg, q, "[query removed]")
	}
	return msg
}

// withoutURLQueries removes the query of every absolute URL quoted in msg:
// from the "?" up to the next space or quote, leaving punctuation that closes
// the sentence (a ")" or ":" after the URL) in place. The storage host can
// redirect to a second signed link, whose query is a signature too, and a
// RoundTripper's own error can quote it.
func withoutURLQueries(msg string) string {
	isEnd := func(c byte) bool { return c <= ' ' || strings.IndexByte("\"'<>`", c) >= 0 }
	var b strings.Builder
	for i := 0; ; {
		j := strings.Index(msg[i:], "://")
		if j < 0 {
			b.WriteString(msg[i:])
			return b.String()
		}
		k := i + j + len("://")
		for k < len(msg) && !isEnd(msg[k]) && msg[k] != '?' && msg[k] != '#' {
			k++
		}
		b.WriteString(msg[i:k])
		i = k
		if k < len(msg) && msg[k] == '?' {
			end := k
			for end < len(msg) && !isEnd(msg[end]) {
				end++
			}
			for end > k && strings.IndexByte(")]}>,;.:!", msg[end-1]) >= 0 {
				end--
			}
			i = end
		}
	}
}

// resolve turns a link into an absolute URL: an absolute link as it is, a
// relative one against the base URL.
func (t *transport) resolve(raw string) (string, error) {
	ref, err := url.Parse(raw)
	if err != nil {
		return "", &Error{Kind: KindServer, Message: "the link route answered an unreadable link"}
	}
	if ref.IsAbs() {
		return raw, nil
	}
	base, err := url.Parse(t.baseURL + "/")
	if err != nil {
		return "", &Error{Kind: KindConfiguration, Message: err.Error()}
	}
	return base.ResolveReference(ref).String(), nil
}

// signedLinkError is the error for a failed signed-link fetch. The kind
// follows the status as everywhere else; the message never repeats the
// storage host's body, which can quote the link's signature.
func signedLinkError(resp *http.Response) *Error {
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	e := errorFromResponse(resp.StatusCode, errorBody{}, resp.Header)
	e.Message = "fetching the file from its signed link failed with HTTP " + strconv.Itoa(resp.StatusCode) +
		"; call again for a new link"
	return e
}

// clock reports the time the poll budget is measured against.
func (t *transport) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// waitPoll waits d between polls, or until ctx is done; false if ctx ended.
func (t *transport) waitPoll(ctx context.Context, d time.Duration) bool {
	if t.pollWait != nil {
		return t.pollWait(ctx, d)
	}
	return t.sleep(ctx, d)
}

// sameOrigin reports whether u has the base URL's scheme, host and port.
func (t *transport) sameOrigin(u *url.URL) bool {
	base, err := url.Parse(t.baseURL)
	if err != nil || u == nil {
		return false
	}
	return origin(u) == origin(base)
}

func origin(u *url.URL) string {
	port := u.Port()
	if port == "" {
		switch strings.ToLower(u.Scheme) {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Hostname()) + ":" + port
}

// sameOriginURL is sameOrigin for a URL given as text.
func (t *transport) sameOriginURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && t.sameOrigin(u)
}
