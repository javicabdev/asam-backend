package config

import (
	"slices"
	"testing"
)

func TestConfig_AllowedOrigins(t *testing.T) {
	tests := []struct {
		name    string
		baseURL string
		extra   string
		want    []string
	}{
		{name: "base url only", baseURL: "https://mutuaasam.org", want: []string{"https://mutuaasam.org"}},
		{name: "trailing slash is dropped", baseURL: "https://mutuaasam.org/", want: []string{"https://mutuaasam.org"}},
		{
			name:    "extra origins are trimmed and deduplicated",
			baseURL: "https://mutuaasam.org",
			extra:   " https://www.mutuaasam.org , https://mutuaasam.org,,http://localhost:4173/",
			want:    []string{"https://mutuaasam.org", "https://www.mutuaasam.org", "http://localhost:4173"},
		},
		{name: "nothing configured", want: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &Config{BaseURL: tt.baseURL, CORSAllowedOrigins: tt.extra}

			if got := cfg.AllowedOrigins(); !slices.Equal(got, tt.want) {
				t.Errorf("AllowedOrigins() = %v, want %v", got, tt.want)
			}
		})
	}
}
