package webserver

import "testing"

func TestValidateWebServerConfigPath(t *testing.T) {
	tests := []struct {
		name, path, server string
		wantErr bool
	}{
		{"nginx sites available", "/etc/nginx/sites-available/example.conf", "nginx", false},
		{"nginx conf.d", "/etc/nginx/conf.d/example.conf", "nginx", false},
		{"nginx rejects ssh config", "/etc/ssh/sshd_config", "nginx", true},
		{"nginx rejects symlink-style relative traversal", "/etc/nginx/sites-available/../nginx.conf", "nginx", true},
		{"apache sites available", "/etc/apache2/sites-available/example.conf", "apache", false},
		{"apache conf available", "/etc/apache2/conf-available/example.conf", "apache", false},
		{"apache httpd conf.d", "/etc/httpd/conf.d/example.conf", "apache", false},
		{"apache rejects nginx path", "/etc/nginx/conf.d/example.conf", "apache", true},
		{"reject root config", "/etc/ssh/sshd_config", "apache", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateWebServerConfigPath(tt.path, tt.server)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateWebServerConfigPath(%q, %q) error = %v, wantErr %v", tt.path, tt.server, err, tt.wantErr)
			}
		})
	}
}
