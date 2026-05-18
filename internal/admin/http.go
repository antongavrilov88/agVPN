// Shared JSON-response helpers for the admin + webhook routes. Migrated
// out of internal/webhook when that package was folded into the unified
// router (Step 7).
package admin

import (
	"encoding/json"
	"errors"
	"net/http"
)

// maxBodyBytes caps inbound payload size. Both Stripe and BTCPay deliveries
// stay well under 64KiB; the limit defends against a hostile/buggy client
// streaming indefinitely. http.MaxBytesReader is used (NOT io.LimitReader)
// so oversize payloads surface as a *http.MaxBytesError → 413, instead of
// being silently truncated into a confusing ErrWebhookSignature.
const maxBodyBytes = 65536

// Stripe and BTCPay each define their own signature header name.
const (
	stripeSigHeader = "Stripe-Signature"
	btcpaySigHeader = "BTCPay-Sig"
)

// writeJSON sets Content-Type and writes the encoded body. We accept that a
// late encode error can't be reported back to the client — by then headers
// are already flushed; the error gets swallowed deliberately.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// writeError emits a {"error": msg} body at the given status. Use this for
// every non-422 error response — 422s have an extra "field" key and go
// through writeFieldError instead.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeFieldError emits the {error, field} shape mandated by the Step 7
// quality requirements for validation failures. Always 422.
func writeFieldError(w http.ResponseWriter, msg, field string) {
	writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
		"error": msg,
		"field": field,
	})
}

// writeJSONBodyError translates a readJSONBody error into the right HTTP
// status: 413 for a *http.MaxBytesError (oversize payload), 400 otherwise.
// Centralised so every JSON-accepting admin handler reports limit overruns
// honestly instead of as a generic "invalid json body". Callers must return
// immediately after invoking this.
func writeJSONBodyError(w http.ResponseWriter, err error) {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		writeError(w, http.StatusRequestEntityTooLarge, "payload too large")
		return
	}
	writeError(w, http.StatusBadRequest, "invalid json body")
}
