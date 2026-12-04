package main

import "testing"

func TestOAuthRedirectURIValidation(t *testing.T) {
	cases := []struct {
		uri string
		want bool
	}{
		{"https://client.example/callback", true},
		{"https://client.example:8443/callback?source=desktop", true},
		{"http://localhost:49152/callback", true},
		{"http://127.0.0.1:49152/callback", true},
		{"http://[::1]:49152/callback", true},
		{"com.example.desktop:/oauth2redirect", true},
		{"myapp://oauth/callback", true},
		{"http://client.example/callback", false},
		{"http://localhost.evil.example/callback", false},
		{"javascript:alert(1)", false},
		{"data:text/html,evil", false},
		{"file:///etc/passwd", false},
		{"vbscript:msgbox(1)", false},
		{"ftp://client.example/callback", false},
		{"mailto:attacker@example.com", false},
		{"https://user:password@client.example/callback", false},
		{"https://client.example/callback#fragment", false},
		{"https://client.example/callback#", false},
		{"https://client.example\\\\@attacker.example/callback", false},
		{" https://client.example/callback", false},
		{"", false},
	}
	for _, tc := range cases {
		t.Run(tc.uri, func(t *testing.T) {
			if got := validRedirectURI(tc.uri); got != tc.want {
				t.Fatalf("validRedirectURI(%q) = %v, want %v", tc.uri, got, tc.want)
			}
		})
	}
}
