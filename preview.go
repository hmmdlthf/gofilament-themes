package themes

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SignPreviewURL builds an HMAC-signed preview URL for inspecting a draft theme
// on a tenant storefront before publishing.
func SignPreviewURL(baseURL string, themeID int64, tenantID string, ttl time.Duration, secret string) string {
	if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	exp := time.Now().UTC().Add(ttl).Unix()
	sig := previewMAC(themeID, tenantID, exp, secret)
	sep := "?"
	if strings.Contains(baseURL, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%spreview_theme=%d&preview_exp=%d&preview_sig=%s",
		baseURL, sep, themeID, exp, url.QueryEscape(sig))
}

// VerifyPreviewRequest validates preview_theme, preview_exp, and preview_sig
// query parameters for the given tenantID.
func VerifyPreviewRequest(r *http.Request, tenantID, secret string) (int64, bool) {
	if r == nil || secret == "" || tenantID == "" {
		return 0, false
	}
	q := r.URL.Query()
	return VerifyPreviewParams(q.Get("preview_theme"), tenantID, q.Get("preview_exp"), q.Get("preview_sig"), secret)
}

// VerifyPreviewParams validates explicit preview query parameters.
func VerifyPreviewParams(themeIDRaw, tenantID, expRaw, sig, secret string) (int64, bool) {
	if secret == "" || tenantID == "" || themeIDRaw == "" || expRaw == "" || sig == "" {
		return 0, false
	}
	themeID, err := strconv.ParseInt(themeIDRaw, 10, 64)
	if err != nil || themeID <= 0 {
		return 0, false
	}
	exp, err := strconv.ParseInt(expRaw, 10, 64)
	if err != nil || time.Now().UTC().Unix() > exp {
		return 0, false
	}
	want := previewMAC(themeID, tenantID, exp, secret)
	if !hmac.Equal([]byte(sig), []byte(want)) {
		return 0, false
	}
	return themeID, true
}

func previewMAC(themeID int64, tenantID string, exp int64, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = fmt.Fprintf(mac, "%d|%s|%d", themeID, tenantID, exp)
	return hex.EncodeToString(mac.Sum(nil))
}
