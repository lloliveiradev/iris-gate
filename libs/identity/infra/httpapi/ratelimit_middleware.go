package httpapi

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/iris-gate/iris-gate/libs/identity/application"
	"github.com/iris-gate/iris-gate/libs/identity/infra/ratelimit"
)

const (
	codeRateLimited   = "rate_limited"
	detailRateLimited = "too many requests; retry after the time in the Retry-After header"

	// unknownPeerSubject is shared by every peer without an IP address, so none
	// of them escapes the limit.
	unknownPeerSubject = "unknown"
	// ipv6ClientPrefixBits is the network one IPv6 subscriber usually holds.
	// Counting single addresses would let it rotate through 2^64 of them.
	ipv6ClientPrefixBits = 64
	emailSaltBytes       = 32
)

// RateLimitSubject identifies the caller a rule counts. It reports false when
// the request has no such caller, and the rule is then skipped. The subject
// reaches the RateLimiter as is, so it must not hold personal data or secrets.
type RateLimitSubject func(r *http.Request) (subject string, ok bool)

// RateLimitRule applies one limit to one kind of caller.
type RateLimitRule struct {
	// Name separates the counters of different rules ("login_ip").
	Name  string
	Limit application.RateLimit
	// Limiter holds the counters of the rule. Give each rule its own.
	Limiter application.RateLimiter
	Subject RateLimitSubject
}

// RateLimit returns a middleware that counts each request against rules, in
// order, and answers 429 rate_limited with Retry-After at the first rule that
// refuses it. Later rules are then not counted: put the per-IP rule before the
// per-email one, so a refused address cannot use up the limit of an account.
//
// A limiter failure answers 500: the routes behind this middleware are the
// brute-force targets, so they do not run uncounted.
func RateLimit(rules ...RateLimitRule) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for _, rule := range rules {
				subject, ok := rule.Subject(r)
				if !ok {
					continue
				}
				decision, err := rule.Limiter.Allow(r.Context(), application.RateLimitKey{Rule: rule.Name, Subject: subject}, rule.Limit)
				if err != nil {
					slog.LogAttrs(r.Context(), slog.LevelError, "rate_limit.allow", slog.String("rule", rule.Name), slog.Any("err", err))
					problem(w, r, http.StatusInternalServerError, codeInternal, detailInternal)
					return
				}
				if !decision.Allowed {
					w.Header().Set("Retry-After", strconv.FormatInt(retryAfterSeconds(decision.RetryAfter), 10))
					problem(w, r, http.StatusTooManyRequests, codeRateLimited, detailRateLimited)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// retryAfterSeconds rounds up, so a client that waits as told is not refused
// again, and never answers less than one second.
func retryAfterSeconds(wait time.Duration) int64 {
	seconds := int64(wait / time.Second)
	if wait%time.Second > 0 {
		seconds++
	}
	return max(seconds, 1)
}

// ClientIPSubject counts requests per client address: a single IPv4 address or
// an IPv6 /64 network.
func ClientIPSubject(resolver *ratelimit.ClientIPResolver) RateLimitSubject {
	return func(r *http.Request) (string, bool) {
		addr, ok := resolver.ClientIP(r)
		if !ok {
			return unknownPeerSubject, true
		}
		if addr.Is6() {
			return netip.PrefixFrom(addr, ipv6ClientPrefixBits).Masked().String(), true
		}
		return addr.String(), true
	}
}

// EmailSubject counts requests per `email` member of the JSON body, whatever
// its case. The subject is an HMAC-SHA256 of the email under a random salt
// that lives as long as the returned function, so it is only comparable inside
// this process. Every call to EmailSubject draws a new salt: rules that share a
// counter must share one returned function, or the same email counts twice.
//
// The body is left for the handler to read in full. A body with no readable
// email, or longer than maxAuthBodyBytes, is not counted: the auth handlers
// refuse it with 400.
func EmailSubject() RateLimitSubject {
	salt := make([]byte, emailSaltBytes)
	_, _ = rand.Read(salt) // crypto/rand.Read never returns an error
	return func(r *http.Request) (string, bool) {
		email, ok := peekEmail(r)
		if !ok {
			return "", false
		}
		mac := hmac.New(sha256.New, salt)
		_, _ = mac.Write([]byte(email)) // hash.Hash.Write never returns an error
		return hex.EncodeToString(mac.Sum(nil)), true
	}
}

// peekEmail reads the email of the body and puts the body back. It decodes
// with encoding/json as decodeStrictJSON does, so both pick the same member
// when names repeat or differ in case.
func peekEmail(r *http.Request) (string, bool) {
	original := r.Body
	raw, err := io.ReadAll(io.LimitReader(original, maxAuthBodyBytes+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(raw), original), original}
	if err != nil || len(raw) > maxAuthBodyBytes {
		return "", false
	}
	var body struct {
		Email string `json:"email"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return "", false
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	return email, email != ""
}
