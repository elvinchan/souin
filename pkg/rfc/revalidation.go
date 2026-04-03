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
	rqEtags := splitETags(req.Header.Values("If-None-Match"))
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
		validator.IfNoneMatch = splitETags(ifNoneMatches)
	}

	return &validator
}

type ClientConditionDecision int

const (
	ClientConditionNoAction ClientConditionDecision = iota
	ClientConditionNotModified
	ClientConditionPreconditionFailed
)

// ClientConditionalHeaders stores the client's original conditional request headers
// so they can be evaluated separately from the cache-to-origin revalidation headers.
type ClientConditionalHeaders struct {
	IfModifiedSince   string
	IfNoneMatch       []string
	IfUnmodifiedSince string
	IfMatch           []string
	Range             string
	IfRange           string
}

func splitETags(values []string) []string {
	result := make([]string, 0, len(values))

	for _, value := range values {
		for _, tag := range strings.Split(value, ",") {
			tag = strings.TrimSpace(tag)
			if tag == "" {
				continue
			}
			result = append(result, tag)
		}
	}

	return result
}

func normalizeWeakETag(tag string) string {
	tag = strings.TrimSpace(tag)
	if strings.HasPrefix(tag, "W/") {
		return strings.TrimSpace(strings.TrimPrefix(tag, "W/"))
	}

	return tag
}

func weakCompareETag(a, b string) bool {
	return normalizeWeakETag(a) == normalizeWeakETag(b)
}

func strongCompareETag(a, b string) bool {
	return strings.TrimSpace(a) == strings.TrimSpace(b)
}

// ReadClientConditions captures the client's original conditional headers without
// mutating the request so they can be evaluated against a cached or revalidated response.
func ReadClientConditions(req *http.Request) ClientConditionalHeaders {
	return ClientConditionalHeaders{
		IfModifiedSince:   req.Header.Get("If-Modified-Since"),
		IfNoneMatch:       splitETags(req.Header.Values("If-None-Match")),
		IfUnmodifiedSince: req.Header.Get("If-Unmodified-Since"),
		IfMatch:           splitETags(req.Header.Values("If-Match")),
		Range:             req.Header.Get("Range"),
		IfRange:           req.Header.Get("If-Range"),
	}
}

// SaveAndStripClientConditions saves the client's conditional headers, removes them
// from the request, and injects the cached response's Last-Modified/ETag as conditional
// headers for upstream revalidation. This ensures the origin receives cache-based
// conditions rather than client-based ones.
func SaveAndStripClientConditions(req *http.Request, cachedHeader http.Header) ClientConditionalHeaders {
	saved := ReadClientConditions(req)

	// Strip client conditional headers
	req.Header.Del("If-Modified-Since")
	req.Header.Del("If-None-Match")
	req.Header.Del("If-Unmodified-Since")
	req.Header.Del("If-Match")

	// Inject cached response's validators for upstream revalidation
	if cachedHeader != nil {
		if etag := cachedHeader.Get("ETag"); etag != "" {
			req.Header.Set("If-None-Match", etag)
		} else if lm := cachedHeader.Get("Last-Modified"); lm != "" {
			req.Header.Set("If-Modified-Since", lm)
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
// cache proxy should synthesize a conditional response for the client.
// Per RFC 7232 Section 6, If-None-Match takes precedence over If-Modified-Since.
func EvaluateClientConditions(saved ClientConditionalHeaders, responseHeader http.Header, method string) ClientConditionDecision {
	if responseHeader == nil || saved.Range != "" || saved.IfRange != "" {
		return ClientConditionNoAction
	}

	responseETag := responseHeader.Get("ETag")
	lastModifiedValue := responseHeader.Get("Last-Modified")

	// If-Match
	if len(saved.IfMatch) > 0 {
		matched := false
		for _, clientETag := range saved.IfMatch {
			if clientETag == "*" {
				matched = true
				break
			}
			if responseETag != "" && strongCompareETag(clientETag, responseETag) {
				matched = true
				break
			}
		}
		if !matched {
			return ClientConditionPreconditionFailed
		}
	}

	// If-Unmodified-Since
	if saved.IfUnmodifiedSince != "" && lastModifiedValue != "" {
		clientIUS, err := time.Parse(time.RFC1123, saved.IfUnmodifiedSince)
		if err == nil {
			if responseLM, err := time.Parse(time.RFC1123, lastModifiedValue); err == nil && responseLM.After(clientIUS) {
				return ClientConditionPreconditionFailed
			}
		}
	}

	// If-None-Match takes precedence (RFC 7232 Section 6)
	if len(saved.IfNoneMatch) > 0 {
		for _, clientETag := range saved.IfNoneMatch {
			if clientETag == "*" || (responseETag != "" && weakCompareETag(clientETag, responseETag)) {
				if method == http.MethodGet || method == http.MethodHead {
					return ClientConditionNotModified
				}
				return ClientConditionPreconditionFailed
			}
		}
		return ClientConditionNoAction
	}

	// If-Modified-Since
	if saved.IfModifiedSince != "" && lastModifiedValue != "" && (method == http.MethodGet || method == http.MethodHead) {
		clientIMS, err := time.Parse(time.RFC1123, saved.IfModifiedSince)
		if err == nil {
			if responseLM, err := time.Parse(time.RFC1123, lastModifiedValue); err == nil && !responseLM.After(clientIMS) {
				return ClientConditionNotModified
			}
		}
	}

	return ClientConditionNoAction
}
