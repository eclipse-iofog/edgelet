package utils //nolint:revive // legacy package name

import (
	"path/filepath"
	"testing"
)

func TestDefaultControllerCertPath(t *testing.T) {
	tests := []struct {
		name        string
		osEnv       string
		goosEnv     string
		programData string
		edgeletPath string
		want        string
	}{
		{name: "linux", want: "/etc/edgelet/cert.crt"},
		{
			name:        "windows uses ProgramData",
			osEnv:       "Windows_NT",
			programData: `D:\Data`,
			want:        filepath.Join(`D:\Data`, "Edgelet", "config", "cert.crt"),
		},
		{
			name:  "windows without ProgramData falls back to C:\\ProgramData",
			osEnv: "Windows_NT",
			want:  filepath.Join(`C:\ProgramData`, "Edgelet", "config", "cert.crt"),
		},
		{
			name:        "windows uses EDGELET_PATH",
			goosEnv:     "windows",
			edgeletPath: `E:\Edgelet`,
			want:        filepath.Join(`E:\Edgelet`, "config", "cert.crt"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("OS", tt.osEnv)
			t.Setenv("GOOS", tt.goosEnv)
			t.Setenv("ProgramData", tt.programData)
			t.Setenv("EDGELET_PATH", tt.edgeletPath)
			if got := DefaultControllerCertPath(); got != tt.want {
				t.Fatalf("DefaultControllerCertPath() = %q, want %q", got, tt.want)
			}
		})
	}
}
