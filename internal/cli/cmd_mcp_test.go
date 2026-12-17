package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestDeriveLoopbackPublicURL(t *testing.T) {
	t.Parallel()

	cases := []struct {
		addr    string
		want    string
		wantErr bool
	}{
		{addr: "127.0.0.1:8080", want: "http://127.0.0.1:8080"},
		{addr: "localhost:9090", want: "http://localhost:9090"},
		{addr: "[::1]:8080", want: "http://[::1]:8080"},
		{addr: ":8080", wantErr: true},
		{addr: "0.0.0.0:8080", wantErr: true},
		{addr: "127.0.0.1:0", wantErr: true},
		{addr: "not-an-addr", wantErr: true},
	}

	for _, tc := range cases {
		got, err := deriveLoopbackPublicURL(tc.addr)
		if tc.wantErr {
			if err == nil {
				t.Errorf("deriveLoopbackPublicURL(%q) expected error, got %q", tc.addr, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("deriveLoopbackPublicURL(%q) unexpected error: %v", tc.addr, err)
			continue
		}
		if got != tc.want {
			t.Errorf("deriveLoopbackPublicURL(%q) = %q, want %q", tc.addr, got, tc.want)
		}
	}
}

func TestMCPServeRejectsMixedModeFlags(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{
			name:    "http flag without --http",
			args:    []string{"--allowed-instances", "*.polario.de"},
			wantErr: "--allowed-instances requires --http",
		},
		{
			name:    "public-url without --http",
			args:    []string{"--public-url", "https://polario-mcp.example.com"},
			wantErr: "--public-url requires --http",
		},
		{
			name:    "stdio flag with --http",
			args:    []string{"--http", "127.0.0.1:8080", "--no-browser"},
			wantErr: "--no-browser is only valid in stdio mode",
		},
		{
			name:    "non-loopback --http without --public-url",
			args:    []string{"--http", ":8080"},
			wantErr: "--public-url",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			app := &App{
				Stdout: &stdout,
				Stderr: &stderr,
			}
			cmd := newMCPServeCmd(app)
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
			cmd.SetArgs(tc.args)
			err := cmd.ExecuteContext(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("args %v: got err=%v, want substring %q", tc.args, err, tc.wantErr)
			}
		})
	}
}
