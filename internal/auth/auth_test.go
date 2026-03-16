package auth

import (
	"encoding/json"
	"testing"
)

func TestUserInfoJSON(t *testing.T) {
	tests := []struct {
		name string
		user UserInfo
	}{
		{
			name: "all fields populated",
			user: UserInfo{
				LoginName:     "alice@example.com",
				DisplayName:   "Alice Smith",
				ProfilePicURL: "https://example.com/alice.png",
				ID:            "12345",
			},
		},
		{
			name: "empty fields",
			user: UserInfo{},
		},
		{
			name: "partial fields",
			user: UserInfo{
				LoginName:   "bob",
				DisplayName: "Bob",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.user)
			if err != nil {
				t.Fatalf("Marshal error: %v", err)
			}

			var got UserInfo
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatalf("Unmarshal error: %v", err)
			}

			if got.LoginName != tt.user.LoginName {
				t.Errorf("LoginName = %q, want %q", got.LoginName, tt.user.LoginName)
			}
			if got.DisplayName != tt.user.DisplayName {
				t.Errorf("DisplayName = %q, want %q", got.DisplayName, tt.user.DisplayName)
			}
			if got.ProfilePicURL != tt.user.ProfilePicURL {
				t.Errorf("ProfilePicURL = %q, want %q", got.ProfilePicURL, tt.user.ProfilePicURL)
			}
			if got.ID != tt.user.ID {
				t.Errorf("ID = %q, want %q", got.ID, tt.user.ID)
			}
		})
	}
}

func TestUserInfoJSONFieldNames(t *testing.T) {
	user := UserInfo{
		LoginName:     "test",
		DisplayName:   "Test User",
		ProfilePicURL: "https://example.com/pic.png",
		ID:            "42",
	}

	data, err := json.Marshal(user)
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}

	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal to map error: %v", err)
	}

	expectedKeys := []string{"login_name", "display_name", "profile_pic_url", "id"}
	for _, key := range expectedKeys {
		if _, ok := raw[key]; !ok {
			t.Errorf("expected JSON key %q not found", key)
		}
	}
}

func TestUserInfoFromJSON(t *testing.T) {
	jsonStr := `{"login_name":"carol","display_name":"Carol","profile_pic_url":"https://example.com/carol.png","id":"99"}`

	var user UserInfo
	if err := json.Unmarshal([]byte(jsonStr), &user); err != nil {
		t.Fatalf("Unmarshal error: %v", err)
	}

	if user.LoginName != "carol" {
		t.Errorf("LoginName = %q, want %q", user.LoginName, "carol")
	}
	if user.DisplayName != "Carol" {
		t.Errorf("DisplayName = %q, want %q", user.DisplayName, "Carol")
	}
	if user.ProfilePicURL != "https://example.com/carol.png" {
		t.Errorf("ProfilePicURL = %q, want %q", user.ProfilePicURL, "https://example.com/carol.png")
	}
	if user.ID != "99" {
		t.Errorf("ID = %q, want %q", user.ID, "99")
	}
}
