package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// A standing webhook is only a wake signal. Never trust a callback body to
// supply an answer, actor, delivery ID, or command.
func anxWake(secret string, wake func()) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stamp := r.Header.Get("X-ANX-Timestamp")
		seconds, err := strconv.ParseInt(stamp, 10, 64)
		if err != nil || time.Since(time.Unix(seconds, 0)).Abs() > 5*time.Minute {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		signature, ok := strings.CutPrefix(r.Header.Get("X-ANX-Signature"), "sha256=")
		sig, err := hex.DecodeString(signature)
		body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(stamp + "."))
		mac.Write(body)
		if !ok || err != nil || readErr != nil || !hmac.Equal(sig, mac.Sum(nil)) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		wake()
		w.WriteHeader(http.StatusNoContent)
	}
}
