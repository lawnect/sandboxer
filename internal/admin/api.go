package admin

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
)

const (
	apiPrefix     = "/admin/api/v1"
	sessionCookie = "sandboxer_admin_session"
	maxBodyBytes  = 1 << 20
)

// call은 요청 하나의 문맥이다. 핸들러는 이것을 받아 응답 본문과 에러를 돌려준다.
type call struct {
	w   http.ResponseWriter
	r   *http.Request
	c   *Console
	p   *Principal // 로그인이 필요 없는 경로에서는 nil
	ip  string
	who Actor
}

// 핸들러가 돌려주는 값의 모양이다. 그냥 값이면 200이다.
type (
	created   struct{ body any } // 201
	accepted  struct{ body any } // 202
	noContent struct{}           // 204
	handler   func(*call) (any, error)
)

// clientIP는 실제 접속 IP다. 믿는 프록시(--trusted-proxies, 기본은 루프백) 뒤에서는 프록시 주소가 아니라 그 프록시가 알린 클라이언트 주소다.
// 로그인 제한과 감사 기록이 이 값을 쓴다. 규칙은 [clientaddr] 한 곳에 있다.
func clientIP(r *http.Request) string { return clientaddr.IP(r) }

// secureRequest는 브라우저가 TLS로 접속했는지다. 이 서버가 직접 TLS로 받았거나, 믿는 프록시가 https라고 알린 경우다.
func secureRequest(r *http.Request) bool { return clientaddr.Secure(r) }

// route는 핸들러에 검사를 붙여 등록한다: 로그인(auth), 상태를 바꾸는 요청의 Origin·CSRF, 본문 크기, 에러 응답과 로그.
func (c *Console) route(pattern string, auth bool, h handler) {
	method, _, _ := strings.Cut(pattern, " ")
	c.patterns = append(c.patterns, routePattern{pattern: pattern, auth: auth})
	mutating := method != http.MethodGet && method != http.MethodHead
	c.mux.HandleFunc(strings.Replace(pattern, " ", " "+apiPrefix, 1), func(w http.ResponseWriter, r *http.Request) {
		cl := &call{w: w, r: r, c: c, ip: clientIP(r)}
		cl.who = Actor{IP: cl.ip}
		w.Header().Set("Cache-Control", "no-store")
		fail := func(e *Error) { c.writeError(cl, e) }
		if mutating {
			if e := checkSameOrigin(r); e != nil {
				fail(e)
				return
			}
		}
		if auth {
			cookie, err := r.Cookie(sessionCookie)
			token := ""
			if err == nil {
				token = cookie.Value
			}
			p, e := c.store.Authenticate(r.Context(), token)
			if e != nil {
				clearSessionCookie(w, r)
				fail(e)
				return
			}
			cl.p = p
			cl.who = Actor{ID: p.Admin.ID, Name: p.Admin.Name, IP: cl.ip}
			if mutating && !csrfMatches(r.Header.Get("X-CSRF-Token"), p.CSRF) {
				fail(withCause(forbidden("csrf", "the CSRF token is missing or wrong"), errors.New("CSRF token mismatch")))
				return
			}
		}
		body, err := h(cl)
		if err != nil {
			fail(asError(err))
			return
		}
		switch v := body.(type) {
		case noContent:
			w.WriteHeader(http.StatusNoContent)
		case created:
			c.writeJSON(w, http.StatusCreated, v.body)
		case accepted:
			c.writeJSON(w, http.StatusAccepted, v.body)
		default:
			c.writeJSON(w, http.StatusOK, body)
		}
	})
}

func (c *Console) writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("could not write a JSON response", "error", err)
	}
}

// writeError는 실패를 응답으로 쓰고, 실제 원인과 함께 서버 로그에 남긴다.
func (c *Console) writeError(cl *call, e *Error) {
	if e.Status == http.StatusTooManyRequests && e.RetryAfter > 0 {
		cl.w.Header().Set("Retry-After", strconv.Itoa(e.RetryAfter))
	}
	attrs := []any{"method", cl.r.Method, "path", cl.r.URL.Path, "status", e.Status, "code", e.Code, "reason", e.Reason, "field", e.Field, "ip", cl.ip, "message", e.Message}
	if cl.p != nil {
		attrs = append(attrs, "admin", cl.p.Admin.Name)
	}
	if e.Cause != nil {
		attrs = append(attrs, "cause", e.Cause.Error())
	}
	switch {
	case e.Status >= 500:
		slog.Error("admin API request failed", attrs...)
	case e.Status == http.StatusUnauthorized && e.Code == "unauthenticated":
		slog.Info("admin API request without a valid session", attrs...)
	default:
		slog.Warn("admin API request refused", attrs...)
	}
	// 응답에는 원인(Cause)을 싣지 않는다. 내부 실패는 일반 문구만 나간다.
	c.writeJSON(cl.w, e.Status, struct {
		Error *Error `json:"error"`
	}{e})
}

// checkSameOrigin은 상태를 바꾸는 요청이 이 콘솔 화면에서 온 것인지 본다. 브라우저는 모든 비GET fetch에 Origin을 붙인다.
func checkSameOrigin(r *http.Request) *Error {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return withCause(forbidden("forbidden_origin", "cross-site requests are refused"), errors.New("Sec-Fetch-Site: "+site))
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return withCause(forbidden("forbidden_origin", "the Origin header is required"), errors.New("no Origin header on a state-changing request"))
	}
	u, err := url.Parse(origin)
	wantScheme := "http"
	if secureRequest(r) {
		wantScheme = "https"
	}
	if err != nil || u.Scheme != wantScheme || u.Host == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" ||
		canonicalHostPort(u.Host, u.Scheme) != canonicalHostPort(r.Host, wantScheme) {
		return withCause(forbidden("forbidden_origin", "cross-origin requests are refused"), errors.New("Origin "+origin+" does not match Host "+r.Host))
	}
	return nil
}

func csrfMatches(got, want string) bool {
	return got != "" && len(got) == len(want) && constantTimeEqual(got, want)
}

// decode는 JSON 본문을 dst로 읽는다. 알 수 없는 칸과 뒤따르는 데이터는 거절한다.
func decode(cl *call, dst any) *Error {
	mediaType, _, err := mime.ParseMediaType(cl.r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		return &Error{Status: http.StatusUnsupportedMediaType, Code: "unsupported_media_type", Message: "send the body as application/json"}
	}
	dec := json.NewDecoder(http.MaxBytesReader(cl.w, cl.r.Body, maxBodyBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return &Error{Status: http.StatusRequestEntityTooLarge, Code: "too_large", Message: "the request is too large", Cause: err}
		}
		return &Error{Status: http.StatusBadRequest, Code: "bad_request", Message: "the request body is not valid for this endpoint", Cause: err}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return &Error{Status: http.StatusBadRequest, Code: "bad_request", Message: "the request body has extra data", Cause: errors.New("trailing data after the JSON value")}
	}
	return nil
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, token string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: secureRequest(r),
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie(sessionCookie); err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: secureRequest(r),
	})
}

// logSoft는 요청을 실패시키지 않는 문제를 로그에 남긴다(개요의 일부를 못 읽는 경우 등).
func (cl *call) logSoft(message string, err error) {
	slog.Warn(message, "path", cl.r.URL.Path, "error", err)
}
