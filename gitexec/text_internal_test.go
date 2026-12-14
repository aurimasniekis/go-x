package gitexec

import "testing"

func TestRedactTextPasswordWithAt(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, in, want string }{
		{"at in password", "fatal: https://u:p@ss@host/x.git failed", "fatal: https://host/x.git failed"},
		{"plain", "https://u:p@host/x", "https://host/x"},
		{"ssh user kept", "ssh://git@host/x", "ssh://git@host/x"},
		{"at in path kept", "https://host/repo@v1", "https://host/repo@v1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := redactText(tt.in); got != tt.want {
				t.Fatalf("redactText = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSafePath(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"/usr/bin:/bin", "/usr/bin:/bin"},
		{":/usr/bin", "/usr/bin"},
		{"/usr/bin::/bin", "/usr/bin:/bin"},
		{".:rel/bin:/bin:", "/bin"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := safePath(tt.in); got != tt.want {
			t.Errorf("safePath(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
