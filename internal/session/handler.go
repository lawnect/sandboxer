package session

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/lawnect/sandboxer/internal/clientaddr"
)

// Handler는 POST /sessions를 받아 JWT를 세션 id로 바꾼다.
//
// ## 불변식
//   - 페이지와 같은 출처에서만 받는다. Origin 머리글이 서버의 공개 출처와 정확히 같아야 한다(없어도 거절).
//   - 거절 응답에는 짧은 코드만 싣고 실제 이유는 서버 로그에 남긴다. 토큰과 세션 id는 로그에 쓰지 않는다.
//   - 요청 본문은 16 KiB를 넘지 않는다.
type Handler struct {
	Manager *Manager
	// Origin은 페이지의 출처(예: https://sandbox.example.com)다.
	Origin string
}

type exchangeRequest struct {
	Token   string `json:"token"`
	Session string `json:"session"`
}

type exchangeResponse struct {
	Session   string `json:"session"`
	ExpiresAt string `json:"expiresAt"`
	ExpiresIn int    `json:"expiresIn"`
}

func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, status int, code, reason string, extra ...any) {
	if len(reason) > 300 {
		reason = reason[:300] + "..."
	}
	attrs := append([]any{"code", code, "reason", reason, "status", status, "ip", clientaddr.IP(r)}, extra...)
	slog.Warn("proxy session request refused", attrs...)
	writeJSON(w, status, map[string]string{"error": code})
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		h.fail(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "only POST is accepted")
		return
	}
	if origin := r.Header.Get("Origin"); origin != h.Origin {
		h.fail(w, r, http.StatusForbidden, "forbidden_origin", "the Origin header is missing or is not the page's origin", "origin", clip(origin))
		return
	}
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mediaType != "application/json" {
		h.fail(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "the body must be application/json")
		return
	}
	var in exchangeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		h.fail(w, r, http.StatusBadRequest, "bad_request", "the body is not the expected JSON: "+err.Error())
		return
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		h.fail(w, r, http.StatusBadRequest, "bad_request", "the body has data after the JSON object")
		return
	}
	if in.Session != "" && !ValidID(in.Session) {
		h.fail(w, r, http.StatusNotFound, "unknown_session", "the session id has the wrong shape")
		return
	}
	result, rej := h.Manager.Exchange(r.Context(), in.Token, in.Session)
	if rej != nil {
		h.fail(w, r, rej.Status, rej.Code, rej.Reason, "issuer", rej.Issuer, "kid", rej.KID)
		return
	}
	status := http.StatusOK
	if result.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, exchangeResponse{
		Session:   result.ID,
		ExpiresAt: result.ExpiresAt.UTC().Format(time.RFC3339),
		ExpiresIn: int(time.Until(result.ExpiresAt).Seconds()),
	})
}

// MaskPath는 로그에 남길 경로에서 세션 id처럼 보이는 조각을 가린다.
// 퍼센트 인코딩(/%77isp/%61...)으로 우회해도 가릴 수 있도록 각 조각을 디코드해 함께 판정한다.
func MaskPath(path string) string {
	segments := strings.Split(path, "/")
	decoded := make([]string, len(segments))
	for i, segment := range segments {
		if u, err := url.PathUnescape(segment); err == nil {
			decoded[i] = u
		} else {
			decoded[i] = segment
		}
	}
	for i, segment := range segments {
		if looksOpaque(segment) || looksOpaque(decoded[i]) || (i > 0 && decoded[i-1] == "wisp" && decoded[i] != "") {
			segments[i] = "[session]"
		}
	}
	return strings.Join(segments, "/")
}

// maskedQueryKeys는 값이 비밀이므로 항상 가리는 질의 키다.
var maskedQueryKeys = map[string]bool{"sid": true, "session": true, "token": true, "jwt": true, "s": true}

// MaskQuery는 로그에 남길 질의 문자열에서 세션 id·토큰을 가린다.
func MaskQuery(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		key, value, hasValue := strings.Cut(part, "=")
		if !hasValue {
			continue
		}
		dk, errK := url.QueryUnescape(key)
		if errK != nil {
			dk = key
		}
		dv, errV := url.QueryUnescape(value)
		if errV != nil {
			dv = value
		}
		if maskedQueryKeys[strings.ToLower(key)] || maskedQueryKeys[strings.ToLower(dk)] || looksOpaque(value) || looksOpaque(dv) {
			parts[i] = key + "=[session]"
		}
	}
	return strings.Join(parts, "&")
}

// looksOpaque는 무작위 세션 id·토큰 조각(22자 이상의 base64url 또는 3조각 JWT)처럼 보이는 문자열인지 본다.
func looksOpaque(s string) bool {
	if len(s) < 22 {
		return false
	}
	dots := 0
	for _, r := range s {
		if r == '.' {
			dots++
			continue
		}
		if !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return dots == 0 || dots == 2
}
