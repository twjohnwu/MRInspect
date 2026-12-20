package gitlab

import (
	"errors"
	"net/http"
)

// tokenHeader carries the GitLab access token on API requests.
const tokenHeader = "PRIVATE-TOKEN"

// maxRedirects is net/http's own default redirect limit.
const maxRedirects = 10

// RedirectPolicy is an http.Client CheckRedirect function that keeps following
// redirects but never forwards the PRIVATE-TOKEN header off the original
// origin. net/http strips only the standard auth headers on a cross-host
// redirect, so without this the token would reach, for example, the object
// storage a job-artifact download is redirected to. The header is dropped when
// the target's scheme or host (port included) differs from the original
// request's, which also covers an https to http downgrade on the same host.
func RedirectPolicy(req *http.Request, via []*http.Request) error {
	if len(via) >= maxRedirects {
		return errors.New("stopped after 10 redirects")
	}
	original := via[0].URL
	if req.URL.Scheme != original.Scheme || req.URL.Host != original.Host {
		req.Header.Del(tokenHeader)
	}
	return nil
}
