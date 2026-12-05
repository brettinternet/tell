package listen

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const pushoverPrefix = "/pushover/"

var (
	pushoverKeyPattern  = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	pushoverHMACPattern = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

func pushoverSpec(source SourceOptions) (sourceSpec, error) {
	if source.Secret == "" {
		return sourceSpec{}, errors.New("pushover callback secret is required")
	}
	if err := validLoopbackAddr(source.Addr); err != nil {
		return sourceSpec{}, err
	}
	return sourceSpec{name: "pushover", mount: func(router *httpRouter) error {
		return router.mount("pushover", source.Addr, pushoverPrefix, func(a *admission, receipt func(Envelope, string), readers chan struct{}) http.Handler {
			return pushoverHandler(source.Secret, a, receipt, readers)
		})
	}}, nil
}

func pushoverHandler(secret string, admission *admission, receipt func(Envelope, string), readers chan struct{}) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, pushoverPrefix) || r.URL.EscapedPath() != r.URL.Path {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Method != http.MethodPost {
			receipt(Envelope{}, "rejected reason=method_not_allowed")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, pushoverPrefix)
		key, hmacHex, hasSlash := strings.Cut(rest, "/")
		if strings.Contains(hmacHex, "/") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if !hasSlash || key == "." || key == ".." || !pushoverKeyPattern.MatchString(key) || !pushoverHMACPattern.MatchString(hmacHex) {
			receipt(Envelope{}, "rejected reason=invalid_signature")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		provided, err := hex.DecodeString(hmacHex)
		if err != nil || len(provided) != sha256.Size {
			receipt(Envelope{}, "rejected reason=invalid_signature")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write([]byte(key))
		if !hmac.Equal(provided, mac.Sum(nil)) {
			receipt(Envelope{}, "rejected reason=invalid_signature")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !pushoverContentType(r.Header) || !githubIdentityEncoding(r.Header) {
			receipt(Envelope{}, "rejected reason=malformed_payload")
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		select {
		case readers <- struct{}{}:
			defer func() { <-readers }()
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if admission.isClosed() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.ContentLength > rawLimit {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, rawLimit+1))
		if err != nil {
			if admission.isClosed() || r.Context().Err() != nil {
				w.WriteHeader(http.StatusServiceUnavailable)
			} else {
				receipt(Envelope{}, "rejected reason=malformed_payload")
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		if len(raw) > rawLimit {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			return
		}
		if admission.isClosed() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		event, encoded, err := pushoverEnvelope(key, raw, time.Now())
		if err != nil {
			if errors.Is(err, errEnvelopeTooLarge) {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
			} else {
				receipt(Envelope{}, "rejected reason=malformed_payload")
				w.WriteHeader(http.StatusBadRequest)
			}
			return
		}
		digest := pushoverDigest(key, raw)
		switch admission.admitWithDigest(event, encoded, time.Now(), &digest) {
		case "accepted":
			receipt(event, "accepted")
			w.WriteHeader(http.StatusAccepted)
		case "duplicate":
			receipt(event, "duplicate")
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
}

func pushoverContentType(header http.Header) bool {
	value, ok := singleValue(header, "Content-Type")
	if !ok {
		return false
	}
	mediaType, params, err := mime.ParseMediaType(value)
	if err != nil || mediaType != "application/x-www-form-urlencoded" {
		return false
	}
	for key, val := range params {
		if key != "charset" || !strings.EqualFold(val, "utf-8") && !strings.EqualFold(val, "utf8") {
			return false
		}
	}
	return true
}

func pushoverDigest(key string, raw []byte) [32]byte {
	h := sha256.New()
	_, _ = h.Write([]byte("pushover\x00"))
	_, _ = h.Write([]byte(key))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(raw)
	var digest [32]byte
	h.Sum(digest[:0])
	return digest
}

func singleFormField(values url.Values, name string) (value string, present, ok bool) {
	items, exists := values[name]
	if !exists || len(items) == 0 {
		return "", false, true
	}
	if len(items) != 1 {
		return "", true, false
	}
	v := items[0]
	if !utf8.ValidString(v) {
		return "", true, false
	}
	for _, c := range v {
		if unicode.IsControl(c) {
			return "", true, false
		}
	}
	return v, true, true
}

func pushoverEnvelope(key string, raw []byte, now time.Time) (Envelope, []byte, error) {
	if !utf8.Valid(raw) {
		return Envelope{}, nil, errors.New("invalid form body")
	}
	values, err := url.ParseQuery(string(raw))
	if err != nil {
		return Envelope{}, nil, errors.New("invalid form body")
	}
	receiptID, present, ok := singleFormField(values, "receipt")
	if !ok || !present || !metadata(receiptID, 256) {
		return Envelope{}, nil, errors.New("missing or invalid receipt")
	}
	acknowledged, present, ok := singleFormField(values, "acknowledged")
	if !ok || !present || acknowledged != "1" {
		return Envelope{}, nil, errors.New("missing or invalid acknowledged field")
	}

	keyJSON, err := json.Marshal(key)
	if err != nil {
		return Envelope{}, nil, err
	}
	receiptJSON, err := json.Marshal(receiptID)
	if err != nil {
		return Envelope{}, nil, err
	}
	data := map[string]json.RawMessage{
		"key":          keyJSON,
		"receipt":      receiptJSON,
		"acknowledged": json.RawMessage("true"),
	}
	for _, fieldName := range []string{"acknowledged_at", "acknowledged_by", "acknowledged_by_device"} {
		val, exists, valid := singleFormField(values, fieldName)
		if !valid {
			return Envelope{}, nil, errors.New("invalid form field")
		}
		if exists && val != "" {
			encodedField, err := json.Marshal(val)
			if err != nil {
				return Envelope{}, nil, err
			}
			data[fieldName] = encodedField
		}
	}
	event := Envelope{
		SchemaVersion: 1,
		Source:        "pushover",
		Type:          "acknowledged",
		ID:            receiptID,
		ReceivedAt:    now.UTC().Format("2006-01-02T15:04:05.000Z"),
		Data:          data,
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return Envelope{}, nil, err
	}
	if len(encoded) > envelopeLimit {
		return Envelope{}, nil, errEnvelopeTooLarge
	}
	return event, append(encoded, '\n'), nil
}
