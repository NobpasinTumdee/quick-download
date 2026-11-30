package downloader

import (
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

// Error codes let the UI explain a failure in the user's language instead of
// showing the engine's English message. Error still carries the detail.
const (
	// CodeLinkExpired: a signed, time-limited CDN URL was refused. Retrying
	// the same URL cannot work; only a fresh one from the page can.
	CodeLinkExpired = "link_expired"
)

// StatusError is an HTTP reply the engine could not use.
type StatusError struct {
	Code   int
	Status string
}

func (e *StatusError) Error() string { return "server replied " + e.Status }

// statusError builds a StatusError from a response.
func statusError(resp *http.Response) error {
	return &StatusError{Code: resp.StatusCode, Status: resp.Status}
}

// permanent reports whether retrying the same request is pointless.
func permanent(err error) bool {
	var se *StatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.Code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}

// signedParams are query parameters that make a URL a signed, expiring link.
// The list is deliberately generic (it is not a site adapter): Meta's CDNs use
// "oe" (expiry) with "oh" (hash); S3/CloudFront/GCS/Azure use the others.
var signedParams = []string{
	"oe", "oh", "expires", "x-amz-expires", "x-amz-signature", "x-goog-expires",
	"x-goog-signature", "se", "sig", "signature", "token", "policy", "key-pair-id",
	"hdnts", "hdnea", "e", "st",
}

// IsSignedURL reports whether a URL carries an expiry or signature parameter.
func IsSignedURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	q := u.Query()
	for key := range q {
		k := strings.ToLower(key)
		for _, p := range signedParams {
			if k == p {
				// "e" and "st" are too short to trust on their own; they count
				// only next to another signing parameter.
				if p == "e" || p == "st" {
					continue
				}
				return true
			}
		}
	}
	return false
}

// ytDlpHTTPErrorRe finds the status yt-dlp reports in its error lines.
var ytDlpHTTPErrorRe = regexp.MustCompile(`HTTP Error (\d{3})`)

// failureCode classifies a failed job for the UI.
func failureCode(rawURL string, err error) string {
	if isDRMError(err) {
		return CodeDRM
	}
	if errors.Is(err, errLive) {
		return CodeLive
	}
	code := 0
	var se *StatusError
	if errors.As(err, &se) {
		code = se.Code
	} else if m := ytDlpHTTPErrorRe.FindStringSubmatch(err.Error()); m != nil {
		code, _ = strconv.Atoi(m[1])
	}
	switch code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusGone:
		if IsSignedURL(rawURL) {
			return CodeLinkExpired
		}
	}
	return ""
}
