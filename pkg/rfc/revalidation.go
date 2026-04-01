package rfc

import (
	"net/http"
	"strings"
	"time"

	"github.com/darkweak/storages/core"
)

type Revalidator struct {
	Matched                     bool
	IfNoneMatchPresent          bool
	IfMatchPresent              bool
	IfModifiedSincePresent      bool
	IfUnmodifiedSincePresent    bool
	IfUnmotModifiedSincePresent bool
	NeedRevalidation            bool
	NotModified                 bool
	IfModifiedSince             time.Time
	IfUnmodifiedSince           time.Time
	IfNoneMatch                 []string
	IfMatch                     []string
	RequestETags                []string
	ResponseETag                string
}

func ParseRequest(req *http.Request) *core.Revalidator {
	var rqEtags []string
	if len(req.Header.Get("If-None-Match")) > 0 {
		rqEtags = strings.Split(req.Header.Get("If-None-Match"), ",")
	}
	for i, tag := range rqEtags {
		rqEtags[i] = strings.Trim(tag, " ")
	}
	validator := core.Revalidator{
		NotModified:  len(rqEtags) > 0,
		RequestETags: rqEtags,
	}
	// If-Modified-Since
	if ifModifiedSince := req.Header.Get("If-Modified-Since"); ifModifiedSince != "" {
		validator.IfModifiedSincePresent = true
		validator.IfModifiedSince, _ = time.Parse(time.RFC1123, ifModifiedSince)
		validator.NeedRevalidation = true
	}

	// If-Unmodified-Since
	if ifUnmodifiedSince := req.Header.Get("If-Unmodified-Since"); ifUnmodifiedSince != "" {
		validator.IfUnmodifiedSincePresent = true
		validator.IfUnmodifiedSince, _ = time.Parse(time.RFC1123, ifUnmodifiedSince)
		validator.NeedRevalidation = true
	}

	// If-None-Match
	if ifNoneMatches := req.Header.Values("If-None-Match"); len(ifNoneMatches) > 0 {
		validator.IfNoneMatchPresent = true
		validator.IfNoneMatch = ifNoneMatches
	}

	return &validator
}

// ClientConditionalHeaders stores the client's original conditional request headers
// so they can be evaluated separately from the cache-to-origin revalidation headers.
type ClientConditionalHeaders struct {
	IfModifiedSince   string
	IfNoneMatch       []string
	IfUnmodifiedSince string
	IfMatch           []string
}

// SaveAndStripClientConditions saves the client's conditional headers, removes them
// from the request, and injects the cached response's Last-Modified/ETag as conditional
// headers for upstream revalidation. This ensures the origin receives cache-based
// conditions rather than client-based ones.
func SaveAndStripClientConditions(req *http.Request, cachedHeader http.Header) ClientConditionalHeaders {
	saved := ClientConditionalHeaders{
		IfModifiedSince:   req.Header.Get("If-Modified-Since"),
		IfNoneMatch:       req.Header.Values("If-None-Match"),
		IfUnmodifiedSince: req.Header.Get("If-Unmodified-Since"),
		IfMatch:           req.Header.Values("If-Match"),
	}

	// Strip client conditional headers
	req.Header.Del("If-Modified-Since")
	req.Header.Del("If-None-Match")
	req.Header.Del("If-Unmodified-Since")
	req.Header.Del("If-Match")

	// Inject cached response's validators for upstream revalidation
	if cachedHeader != nil {
		if lm := cachedHeader.Get("Last-Modified"); lm != "" {
			req.Header.Set("If-Modified-Since", lm)
		}
		if etag := cachedHeader.Get("ETag"); etag != "" {
			req.Header.Set("If-None-Match", etag)
		}
	}

	return saved
}

// RestoreClientConditions restores the client's original conditional headers back
// onto the request, removing any cache-based conditional headers that were injected
// for upstream revalidation.
func RestoreClientConditions(req *http.Request, saved ClientConditionalHeaders) {
	req.Header.Del("If-Modified-Since")
	req.Header.Del("If-None-Match")
	req.Header.Del("If-Unmodified-Since")
	req.Header.Del("If-Match")

	if saved.IfModifiedSince != "" {
		req.Header.Set("If-Modified-Since", saved.IfModifiedSince)
	}
	for _, v := range saved.IfNoneMatch {
		req.Header.Add("If-None-Match", v)
	}
	if saved.IfUnmodifiedSince != "" {
		req.Header.Set("If-Unmodified-Since", saved.IfUnmodifiedSince)
	}
	for _, v := range saved.IfMatch {
		req.Header.Add("If-Match", v)
	}
}

// EvaluateClientConditions checks the client's original conditional headers against
// the final response headers (after upstream revalidation) to determine whether the
// cache proxy should return 304 Not Modified to the client.
// Returns true if a 304 response should be sent.
// Per RFC 7232 Section 6, If-None-Match takes precedence over If-Modified-Since.
func EvaluateClientConditions(saved ClientConditionalHeaders, responseHeader http.Header) bool {
	if responseHeader == nil {
		return false
	}

	// If-None-Match takes precedence (RFC 7232 Section 6)
	if len(saved.IfNoneMatch) > 0 {
		responseETag := responseHeader.Get("ETag")
		if responseETag != "" {
			for _, clientETag := range saved.IfNoneMatch {
				clientETag = strings.TrimSpace(clientETag)
				if clientETag == "*" || clientETag == responseETag {
					return true
				}
			}
		}
		return false
	}

	// If-Modified-Since
	if saved.IfModifiedSince != "" {
		clientIMS, err := time.Parse(time.RFC1123, saved.IfModifiedSince)
		if err == nil {
			if lm := responseHeader.Get("Last-Modified"); lm != "" {
				responseLM, err := time.Parse(time.RFC1123, lm)
				if err == nil && !responseLM.After(clientIMS) {
					return true
				}
			}
		}
	}

	return false
}
