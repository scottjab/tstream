package auth

import (
	"context"
	"fmt"
	"net/http"

	"tailscale.com/client/local"
)

// UserInfo holds identity information extracted from Tailscale WhoIs.
type UserInfo struct {
	LoginName     string `json:"login_name"`
	DisplayName   string `json:"display_name"`
	ProfilePicURL string `json:"profile_pic_url"`
	ID            string `json:"id"`
}

// IdentifyRequest extracts Tailscale user identity from an HTTP request.
func IdentifyRequest(r *http.Request, lc *local.Client) (*UserInfo, error) {
	who, err := lc.WhoIs(r.Context(), r.RemoteAddr)
	if err != nil {
		return nil, fmt.Errorf("whois failed: %w", err)
	}
	return &UserInfo{
		LoginName:     who.UserProfile.LoginName,
		DisplayName:   who.UserProfile.DisplayName,
		ProfilePicURL: who.UserProfile.ProfilePicURL,
		ID:            fmt.Sprintf("%d", who.UserProfile.ID),
	}, nil
}

// IdentifyConn extracts Tailscale user identity from a raw connection address.
func IdentifyConn(ctx context.Context, addr string, lc *local.Client) (*UserInfo, error) {
	who, err := lc.WhoIs(ctx, addr)
	if err != nil {
		return nil, fmt.Errorf("whois failed: %w", err)
	}
	return &UserInfo{
		LoginName:     who.UserProfile.LoginName,
		DisplayName:   who.UserProfile.DisplayName,
		ProfilePicURL: who.UserProfile.ProfilePicURL,
		ID:            fmt.Sprintf("%d", who.UserProfile.ID),
	}, nil
}
