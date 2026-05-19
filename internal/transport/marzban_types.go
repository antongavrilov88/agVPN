// Package transport: internal JSON-shape types for the Marzban REST API.
//
// Everything in this file is unexported on purpose. Marzban's vocabulary
// (proxies/inbounds/data_limit_reset_strategy) must not leak into other
// packages — callers exchange domain.CreateUserRequest and friends through
// the TransportClient interface, and this file is where that translation
// terminates.
package transport

// Marzban's two recognised user states. The API rejects anything else.
const (
	marzbanStatusActive   = "active"
	marzbanStatusDisabled = "disabled"
)

// Default protocol wiring for newly-provisioned accounts. The inbound tag
// must match the "tag" field in deploy/xray/xray_config.json.template that
// provision_node.sh renders on the node — if the operator renames the
// inbound, this constant must follow (Step 8A documents the contract).
const (
	marzbanProxyVLESS   = "vless"
	marzbanInboundVLESS = "VLESS_XHTTP_INBOUND"
)

// marzbanTokenResponse decodes the OAuth2 password-flow response from
// POST /api/admin/token.
type marzbanTokenResponse struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
}

// marzbanUserCreateRequest is the body for POST /api/user. All fields are
// required by the panel; omitempty is intentionally avoided so we always
// send a complete picture on create.
type marzbanUserCreateRequest struct {
	Username               string                            `json:"username"`
	Proxies                map[string]map[string]interface{} `json:"proxies"`
	Inbounds               map[string][]string               `json:"inbounds"`
	Expire                 int64                             `json:"expire"`
	DataLimit              int64                             `json:"data_limit"`
	DataLimitResetStrategy string                            `json:"data_limit_reset_strategy"`
	Status                 string                            `json:"status"`
}

// marzbanUserUpdateRequest is the body for PUT /api/user/{username}.
//
// Pointer types let us send `"expire": 0` (a meaningful "unlimited" command)
// while still using omitempty to mean "don't touch this field". For value
// types, omitempty + 0 would suppress an intentional zero.
type marzbanUserUpdateRequest struct {
	Expire    *int64 `json:"expire,omitempty"`
	DataLimit *int64 `json:"data_limit,omitempty"`
	Status    string `json:"status,omitempty"`
}

// marzbanUserResponse is the body of POST /api/user and GET /api/user/{username}.
// Only the fields we actually consume are listed; unknown JSON keys are
// discarded by encoding/json, which is the behaviour we want.
type marzbanUserResponse struct {
	Username            string `json:"username"`
	Status              string `json:"status"`
	SubscriptionURL     string `json:"subscription_url"`
	UsedTraffic         int64  `json:"used_traffic"`
	LifetimeUsedTraffic int64  `json:"lifetime_used_traffic"`
	UploadedBytes       int64  `json:"uploaded_bytes"`
	DownloadedBytes     int64  `json:"downloaded_bytes"`
	Expire              int64  `json:"expire"`
	DataLimit           int64  `json:"data_limit"`
}

// marzbanCoreResponse is the body of GET /api/core, used by Ping.
type marzbanCoreResponse struct {
	Version string `json:"version"`
	Started bool   `json:"started"`
}

// marzbanErrorResponse is Marzban's standard error envelope: { "detail": "..." }.
type marzbanErrorResponse struct {
	Detail string `json:"detail"`
}

// defaultCreateBody constructs the create-user payload with our standard
// protocol wiring (VLESS over XHTTP, Caddy-fronted; see Step 8A). Keeping
// this builder here means callers never spell out the proxy/inbound
// vocabulary themselves.
func defaultCreateBody(username string, expire, dataLimit int64) marzbanUserCreateRequest {
	return marzbanUserCreateRequest{
		Username: username,
		Proxies: map[string]map[string]interface{}{
			marzbanProxyVLESS: {},
		},
		Inbounds: map[string][]string{
			marzbanProxyVLESS: {marzbanInboundVLESS},
		},
		Expire:                 expire,
		DataLimit:              dataLimit,
		DataLimitResetStrategy: "no_reset",
		Status:                 marzbanStatusActive,
	}
}
