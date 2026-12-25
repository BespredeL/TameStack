package site

import "testing"

func TestVhostConfigPath(t *testing.T) {
	cases := []struct {
		family   string
		domain   string
		isApache bool
		want     string
	}{
		{"debian", "example.com", false, "/etc/nginx/sites-available/example.com.conf"},
		{"rhel", "example.com", false, "/etc/nginx/conf.d/example.com.conf"},
		{"debian", "example.com", true, "/etc/apache2/sites-available/example.com.conf"},
		{"rhel", "example.com", true, "/etc/httpd/conf.d/example.com.conf"},
	}
	for _, tc := range cases {
		if got := vhostConfigPath(tc.family, tc.domain, tc.isApache); got != tc.want {
			t.Errorf("vhostConfigPath(%q, %q, %v) = %q, want %q", tc.family, tc.domain, tc.isApache, got, tc.want)
		}
	}
}
