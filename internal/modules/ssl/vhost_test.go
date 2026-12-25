package ssl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestBuildApacheSSLConfig(t *testing.T) {
	input := []byte(`<VirtualHost *:80>
    ServerName example.com
    DocumentRoot /var/www/example
    ProxyPassMatch ^/(.*\.php(/.*)?)$ unix:/run/php/php-fpm.sock|fcgi://localhost/var/www/example/
</VirtualHost>

<VirtualHost *:80>
    ServerName other.example
    DocumentRoot /var/www/other
</VirtualHost>
`)
	got, err := buildApacheSSLConfig(input, "example.com", "/etc/letsencrypt/live/example.com/fullchain.pem", "/etc/letsencrypt/live/example.com/privkey.pem")
	if err != nil { t.Fatal(err) }
	text := string(got)
	for _, want := range []string{
		"<VirtualHost *:80>", "<VirtualHost *:443>", "ServerName example.com",
		"DocumentRoot /var/www/example", "ProxyPassMatch", "SSLEngine on",
		"SSLCertificateFile /etc/letsencrypt/live/example.com/fullchain.pem",
		"SSLCertificateKeyFile /etc/letsencrypt/live/example.com/privkey.pem",
		"DocumentRoot /var/www/other",
	} {
		if !strings.Contains(text, want) { t.Errorf("expected result to contain %q:\n%s", want, text) }
	}
	if strings.Count(text, "ServerName example.com") != 2 {
		t.Fatalf("expected the matching HTTP vhost to be cloned exactly once:\n%s", text)
	}
}

func TestBuildApacheSSLConfigUpdatesOnlyMatchingTLSVHost(t *testing.T) {
	input := []byte(`<VirtualHost *:443>
    ServerName example.com
    SSLEngine on
    SSLCertificateFile /old/cert.pem
    SSLCertificateKeyFile /old/key.pem
</VirtualHost>
<VirtualHost *:443>
    ServerName other.example
    SSLCertificateFile /other/cert.pem
    SSLCertificateKeyFile /other/key.pem
</VirtualHost>
`)
	got, err := buildApacheSSLConfig(input, "example.com", "/new/fullchain.pem", "/new/privkey.pem")
	if err != nil { t.Fatal(err) }
	text := string(got)
	if !strings.Contains(text, "SSLCertificateFile /new/fullchain.pem") ||
		!strings.Contains(text, "SSLCertificateFile /other/cert.pem") ||
		strings.Contains(text, "SSLCertificateFile /old/cert.pem") {
		t.Fatalf("unexpected Apache vhost update:\n%s", text)
	}
}

func TestBuildApacheSSLConfigRejectsAmbiguousOrMissingVHost(t *testing.T) {
	_, err := buildApacheSSLConfig([]byte("<VirtualHost *:80>\nServerName other.example\n</VirtualHost>"), "example.com", "/cert", "/key")
	if err == nil { t.Fatal("expected missing matching vhost to fail") }
	ambiguous := []byte("<VirtualHost *:80>\nServerName example.com\n</VirtualHost>\n<VirtualHost *:80>\nServerName example.com\n</VirtualHost>")
	if _, err := buildApacheSSLConfig(ambiguous, "example.com", "/cert", "/key"); err == nil {
		t.Fatal("expected ambiguous Apache vhosts to fail")
	}
}

func TestBuildNginxSSLConfigChangesOnlyMatchingServerBlock(t *testing.T) {
	input := []byte(`server {
    listen 80;
    server_name example.com;
    root /var/www/example;
}
server {
    listen 80;
    server_name other.example;
    root /var/www/other;
}
`)
	got, err := buildNginxSSLConfig(input, "example.com", "/etc/ssl/fullchain.pem", "/etc/ssl/privkey.pem")
	if err != nil { t.Fatal(err) }
	text := string(got)
	for _, want := range []string{"listen 80;", "listen 443 ssl;", "server_name example.com;", "root /var/www/example;", "server_name other.example;", "root /var/www/other;"} {
		if !strings.Contains(text, want) { t.Errorf("expected result to contain %q:\n%s", want, text) }
	}
	if strings.Count(text, "listen 443 ssl;") != 1 { t.Fatalf("expected only the selected server block to change:\n%s", text) }
}

func TestBuildNginxSSLConfigUpdatesOnlyMatchingTLSBlock(t *testing.T) {
	input := []byte(`server {
    listen 443 ssl;
    server_name example.com;
    ssl_certificate /old/cert.pem;
    ssl_certificate_key /old/key.pem;
}
server {
    listen 443 ssl;
    server_name other.example;
    ssl_certificate /other/cert.pem;
    ssl_certificate_key /other/key.pem;
}
`)
	got, err := buildNginxSSLConfig(input, "example.com", "/new/fullchain.pem", "/new/privkey.pem")
	if err != nil { t.Fatal(err) }
	text := string(got)
	if !strings.Contains(text, "ssl_certificate /new/fullchain.pem;") ||
		!strings.Contains(text, "ssl_certificate /other/cert.pem;") ||
		strings.Contains(text, "ssl_certificate /old/cert.pem;") {
		t.Fatalf("unexpected Nginx vhost update:\n%s", text)
	}
}

func TestBuildNginxSSLConfigRejectsAmbiguousOrMissingVHost(t *testing.T) {
	_, err := buildNginxSSLConfig([]byte("server { listen 80; server_name other.example; }"), "example.com", "/cert", "/key")
	if err == nil { t.Fatal("expected missing Nginx vhost to fail") }
	ambiguous := []byte("server { listen 80; server_name example.com; }\nserver { listen 8080; server_name example.com; }")
	if _, err := buildNginxSSLConfig(ambiguous, "example.com", "/cert", "/key"); err == nil {
		t.Fatal("expected ambiguous Nginx vhosts to fail")
	}
}

func TestSSLVHostPaths(t *testing.T) {
	got := sslVHostPaths(false, "example.com", "/custom/vhost.conf")
	if len(got) != 3 || got[0] != "/custom/vhost.conf" || got[1] != "/etc/nginx/sites-available/example.com.conf" {
		t.Fatalf("unexpected paths: %#v", got)
	}
	if bytes.Contains([]byte(strings.Join(got, "\n")), []byte("/etc/apache2")) {
		t.Fatalf("nginx paths contain Apache candidate: %#v", got)
	}
}


type fakeSSLVHostRemote struct {
	files          map[string][]byte
	commands       []string
	commandResults map[string][]int
	writes         []string
	failBackup     bool
	failUpdateOnce bool
}

func (f *fakeSSLVHostRemote) ReadFile(_ context.Context, remotePath string) ([]byte, error) {
	data, ok := f.files[remotePath]
	if !ok {
		return nil, fmt.Errorf("file not found: %s", remotePath)
	}
	return append([]byte(nil), data...), nil
}

func (f *fakeSSLVHostRemote) WriteFile(_ context.Context, remotePath string, content []byte, _ os.FileMode) error {
	f.writes = append(f.writes, remotePath)
	if strings.Contains(remotePath, ".pre-ssl-") && f.failBackup {
		return errors.New("backup write failed")
	}
	if remotePath == "/etc/nginx/sites-available/example.com.conf" && f.failUpdateOnce && !bytes.Equal(content, f.files[remotePath]) {
		f.failUpdateOnce = false
		return errors.New("target write failed")
	}
	f.files[remotePath] = append([]byte(nil), content...)
	return nil
}

func (f *fakeSSLVHostRemote) RunSudo(_ context.Context, command string) ([]byte, []byte, int, error) {
	f.commands = append(f.commands, command)
	if results := f.commandResults[command]; len(results) > 0 {
		code := results[0]
		f.commandResults[command] = results[1:]
		if code != 0 {
			return nil, []byte("simulated command failure"), code, nil
		}
	}
	return []byte("ok"), nil, 0, nil
}

func newFakeSSLVHostRemote() *fakeSSLVHostRemote {
	return &fakeSSLVHostRemote{
		files: map[string][]byte{
			"/etc/nginx/sites-available/example.com.conf": []byte("server {\n    listen 80;\n    server_name example.com;\n    root /var/www/example;\n}\n"),
		},
		commandResults: make(map[string][]int),
	}
}

func TestApplySSLVHostCreatesBackupBeforeChangingConfig(t *testing.T) {
	remote := newFakeSSLVHostRemote()
	original := append([]byte(nil), remote.files["/etc/nginx/sites-available/example.com.conf"]...)

	rollback, err := applySSLVHost(context.Background(), remote, false, "example.com", "/cert/fullchain.pem", "/cert/privkey.pem", "/etc/nginx/sites-available/example.com.conf")
	if err != nil {
		t.Fatalf("applySSLVHost returned error: %v", err)
	}
	if rollback == nil {
		t.Fatal("expected rollback function")
	}
	if len(remote.writes) != 2 || !strings.Contains(remote.writes[0], ".pre-ssl-") || remote.writes[1] != "/etc/nginx/sites-available/example.com.conf" {
		t.Fatalf("expected backup before target write, got %#v", remote.writes)
	}
	if bytes.Equal(original, remote.files["/etc/nginx/sites-available/example.com.conf"]) {
		t.Fatal("expected vhost to be updated")
	}
	if len(remote.commands) != 2 || remote.commands[0] != "nginx -t" || remote.commands[1] != "systemctl reload nginx" {
		t.Fatalf("unexpected validation/reload commands: %#v", remote.commands)
	}
}

func TestApplySSLVHostStopsWhenBackupFails(t *testing.T) {
	remote := newFakeSSLVHostRemote()
	remote.failBackup = true
	original := append([]byte(nil), remote.files["/etc/nginx/sites-available/example.com.conf"]...)

	_, err := applySSLVHost(context.Background(), remote, false, "example.com", "/cert/fullchain.pem", "/cert/privkey.pem", "/etc/nginx/sites-available/example.com.conf")
	if err == nil {
		t.Fatal("expected backup failure")
	}
	if len(remote.writes) != 1 || remote.writes[0] == "/etc/nginx/sites-available/example.com.conf" {
		t.Fatalf("target config must not be written when backup fails: %#v", remote.writes)
	}
	if !bytes.Equal(original, remote.files["/etc/nginx/sites-available/example.com.conf"]) {
		t.Fatal("original vhost changed after backup failure")
	}
	if len(remote.commands) != 0 {
		t.Fatalf("commands must not run after backup failure: %#v", remote.commands)
	}
}

func TestApplySSLVHostRollsBackWhenConfigTestFails(t *testing.T) {
	remote := newFakeSSLVHostRemote()
	remote.commandResults["nginx -t"] = []int{1, 0}
	original := append([]byte(nil), remote.files["/etc/nginx/sites-available/example.com.conf"]...)

	_, err := applySSLVHost(context.Background(), remote, false, "example.com", "/cert/fullchain.pem", "/cert/privkey.pem", "/etc/nginx/sites-available/example.com.conf")
	if err == nil {
		t.Fatal("expected config test failure")
	}
	if !bytes.Equal(original, remote.files["/etc/nginx/sites-available/example.com.conf"]) {
		t.Fatal("original vhost was not restored")
	}
	if len(remote.commands) != 3 || remote.commands[0] != "nginx -t" || remote.commands[1] != "nginx -t" || remote.commands[2] != "systemctl reload nginx" {
		t.Fatalf("unexpected rollback validation commands: %#v", remote.commands)
	}
}

func TestApplySSLVHostRollsBackWhenReloadFails(t *testing.T) {
	remote := newFakeSSLVHostRemote()
	remote.commandResults["systemctl reload nginx"] = []int{1, 0}
	original := append([]byte(nil), remote.files["/etc/nginx/sites-available/example.com.conf"]...)

	_, err := applySSLVHost(context.Background(), remote, false, "example.com", "/cert/fullchain.pem", "/cert/privkey.pem", "/etc/nginx/sites-available/example.com.conf")
	if err == nil {
		t.Fatal("expected reload failure")
	}
	if !bytes.Equal(original, remote.files["/etc/nginx/sites-available/example.com.conf"]) {
		t.Fatal("original vhost was not restored")
	}
	if len(remote.commands) != 4 || remote.commands[0] != "nginx -t" || remote.commands[1] != "systemctl reload nginx" || remote.commands[2] != "nginx -t" || remote.commands[3] != "systemctl reload nginx" {
		t.Fatalf("unexpected rollback validation commands: %#v", remote.commands)
	}
}

func TestApplySSLVHostRollsBackAfterTargetWriteFailure(t *testing.T) {
	remote := newFakeSSLVHostRemote()
	remote.failUpdateOnce = true
	original := append([]byte(nil), remote.files["/etc/nginx/sites-available/example.com.conf"]...)

	_, err := applySSLVHost(context.Background(), remote, false, "example.com", "/cert/fullchain.pem", "/cert/privkey.pem", "/etc/nginx/sites-available/example.com.conf")
	if err == nil {
		t.Fatal("expected target write failure")
	}
	if !bytes.Equal(original, remote.files["/etc/nginx/sites-available/example.com.conf"]) {
		t.Fatal("original vhost was not restored after target write failure")
	}
	if len(remote.commands) != 2 || remote.commands[0] != "nginx -t" || remote.commands[1] != "systemctl reload nginx" {
		t.Fatalf("unexpected rollback validation commands: %#v", remote.commands)
	}
}

func TestSSLConfigCommandsCoverApacheAndNginx(t *testing.T) {
	if got := sslConfigTestCommand(true); !strings.Contains(got, "apache2ctl configtest") || !strings.Contains(got, "httpd -t") {
		t.Fatalf("Apache config test command does not cover supported binaries: %s", got)
	}
	if got := sslReloadCommand(true); !strings.Contains(got, "reload apache2") || !strings.Contains(got, "reload httpd") {
		t.Fatalf("Apache reload command does not cover supported services: %s", got)
	}
	if got := sslConfigTestCommand(false); got != "nginx -t" {
		t.Fatalf("unexpected Nginx config test command: %s", got)
	}
	if got := sslReloadCommand(false); got != "systemctl reload nginx" {
		t.Fatalf("unexpected Nginx reload command: %s", got)
	}
}
