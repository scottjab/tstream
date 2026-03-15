package main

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

// identifyRequest extracts Tailscale user identity from an HTTP request.
func identifyRequest(r *http.Request, lc *local.Client) (*UserInfo, error) {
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

// identifyConn extracts Tailscale user identity from a raw connection address.
func identifyConn(ctx context.Context, addr string, lc *local.Client) (*UserInfo, error) {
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
