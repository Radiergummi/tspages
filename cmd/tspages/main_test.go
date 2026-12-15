package main

import "testing"

func TestAppendOAuthKeyDefaults(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "bare oauth secret gets ephemeral=false",
			in:   "tskey-client-kExample-secret",
			want: "tskey-client-kExample-secret?ephemeral=false",
		},
		{
			name: "explicit params are merged, not replaced",
			in:   "tskey-client-kExample-secret?preauthorized=true",
			want: "tskey-client-kExample-secret?ephemeral=false&preauthorized=true",
		},
		{
			name: "explicit ephemeral is preserved",
			in:   "tskey-client-kExample-secret?ephemeral=true",
			want: "tskey-client-kExample-secret?ephemeral=true",
		},
		{
			name: "ephemeral=false stays as set",
			in:   "tskey-client-kExample-secret?ephemeral=false",
			want: "tskey-client-kExample-secret?ephemeral=false",
		},
		{
			name: "regular auth key is untouched",
			in:   "tskey-auth-kExample-secret",
			want: "tskey-auth-kExample-secret",
		},
		{
			name: "empty key is untouched",
			in:   "",
			want: "",
		},
		{
			name: "malformed query is passed through",
			in:   "tskey-client-kExample-secret?%zz",
			want: "tskey-client-kExample-secret?%zz",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := appendOAuthKeyDefaults(tt.in); got != tt.want {
				t.Errorf("appendOAuthKeyDefaults(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
