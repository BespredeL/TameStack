package ssl

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"tamestack/internal/ssh"
)

var (
	apacheVHostBlock = regexp.MustCompile(`(?is)<VirtualHost\b[^>]*>.*?</VirtualHost>`)
	apacheServerName = regexp.MustCompile(`(?im)^[ \t]*ServerName[ \t]+([^ \t\r\n;]+)`)
	apacheCertLine   = regexp.MustCompile(`(?im)^([ \t]*)SSLCertificateFile[ \t]+[^\r\n]*$`)
	apacheKeyLine    = regexp.MustCompile(`(?im)^([ \t]*)SSLCertificateKeyFile[ \t]+[^\r\n]*$`)
	nginxServerStart = regexp.MustCompile(`(?m)^[ \t]*server[ \t]*\{`)
	nginxServerName  = regexp.MustCompile(`(?im)^[ \t]*server_name[ \t]+([^;]+);`)
	nginxCertLine    = regexp.MustCompile(`(?m)^([ \t]*)ssl_certificate[ \t]+[^;]+;[ \t]*$`)
	nginxKeyLine     = regexp.MustCompile(`(?m)^([ \t]*)ssl_certificate_key[ \t]+[^;]+;[ \t]*$`)
)

type textRange struct {
	start int
	end   int
}

func exactDomainInList(list, domain string) bool {
	for _, item := range strings.Fields(list) {
		if strings.TrimSpace(strings.TrimSuffix(item, ";")) == domain {
			return true
		}
	}
	return false
}

func matchingApacheBlocks(config, domain string) []textRange {
	matches := apacheVHostBlock.FindAllStringIndex(config, -1)
	var selected []textRange
	for _, match := range matches {
		block := config[match[0]:match[1]]
		names := apacheServerName.FindAllStringSubmatch(block, -1)
		for _, name := range names {
			if len(name) > 1 && name[1] == domain {
				selected = append(selected, textRange{start: match[0], end: match[1]})
				break
			}
		}
	}
	return selected
}

// buildApacheSSLConfig clones the matching HTTP vhost so application directives,
// PHP-FPM/proxy settings, aliases and document-root configuration are retained.
func buildApacheSSLConfig(original []byte, domain, certPath, keyPath string) ([]byte, error) {
	config := string(original)
	matches := matchingApacheBlocks(config, domain)
	if len(matches) == 0 {
		return nil, fmt.Errorf("Apache vhost for %s was not found", domain)
	}
	if len(matches) > 2 {
		return nil, fmt.Errorf("multiple Apache vhosts match %s; refusing an ambiguous update", domain)
	}

	var tlsBlock *textRange
	var httpBlock *textRange
	for i := range matches {
		block := config[matches[i].start:matches[i].end]
		openEnd := strings.Index(block, ">")
		if openEnd < 0 {
			return nil, fmt.Errorf("malformed Apache VirtualHost block for %s", domain)
		}
		opening := block[:openEnd+1]
		if regexp.MustCompile(`:[0-9]+`).MatchString(opening) &&
			regexp.MustCompile(`:(443)\b`).MatchString(opening) {
			if tlsBlock != nil {
				return nil, fmt.Errorf("multiple Apache TLS vhosts match %s", domain)
			}
			copy := matches[i]
			tlsBlock = &copy
		} else if regexp.MustCompile(`:(80)\b`).MatchString(opening) {
			if httpBlock != nil {
				return nil, fmt.Errorf("multiple Apache HTTP vhosts match %s", domain)
			}
			copy := matches[i]
			httpBlock = &copy
		}
	}

	if tlsBlock != nil {
		block := config[tlsBlock.start:tlsBlock.end]
		hasCert := apacheCertLine.MatchString(block)
		hasKey := apacheKeyLine.MatchString(block)
		if hasCert != hasKey {
			return nil, fmt.Errorf("Apache TLS vhost contains an incomplete certificate configuration")
		}
		if hasCert {
			block = apacheCertLine.ReplaceAllStringFunc(block, func(line string) string {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				return indent + "SSLCertificateFile " + certPath
			})
			block = apacheKeyLine.ReplaceAllStringFunc(block, func(line string) string {
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				return indent + "SSLCertificateKeyFile " + keyPath
			})
		} else {
			closeAt := strings.LastIndex(strings.ToLower(block), "</virtualhost>")
			if closeAt < 0 {
				return nil, fmt.Errorf("malformed Apache TLS vhost for %s", domain)
			}
			block = block[:closeAt] + "\n    SSLEngine on\n    SSLCertificateFile " + certPath +
				"\n    SSLCertificateKeyFile " + keyPath + "\n" + block[closeAt:]
		}
		return []byte(config[:tlsBlock.start] + block + config[tlsBlock.end:]), nil
	}

	if httpBlock == nil {
		return nil, fmt.Errorf("Apache HTTP vhost for %s was not found", domain)
	}
	block := config[httpBlock.start:httpBlock.end]
	openEnd := strings.Index(block, ">")
	if openEnd < 0 {
		return nil, fmt.Errorf("malformed Apache HTTP vhost for %s", domain)
	}
	opening := block[:openEnd+1]
	portPattern := regexp.MustCompile(`:[ \t]*80\b`)
	if !portPattern.MatchString(opening) {
		return nil, fmt.Errorf("Apache vhost for %s does not have a supported HTTP listener", domain)
	}
	cloneOpening := portPattern.ReplaceAllString(opening, ":443")
	clone := cloneOpening + block[openEnd+1:]
	closeAt := strings.LastIndex(strings.ToLower(clone), "</virtualhost>")
	if closeAt < 0 {
		return nil, fmt.Errorf("malformed Apache HTTP vhost for %s", domain)
	}
	clone = clone[:closeAt] + "\n    SSLEngine on\n    SSLCertificateFile " + certPath +
		"\n    SSLCertificateKeyFile " + keyPath + "\n" + clone[closeAt:]
	return []byte(config + "\n" + clone), nil
}

func nginxServerBlocks(config string) []textRange {
	var blocks []textRange
	for _, start := range nginxServerStart.FindAllStringIndex(config, -1) {
		depth := 0
		end := -1
		for i := start[1] - 1; i < len(config); i++ {
			switch config[i] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = i + 1
				}
				if depth < 0 {
					return nil
				}
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			return nil
		}
		blocks = append(blocks, textRange{start: start[0], end: end})
	}
	return blocks
}

// buildNginxSSLConfig changes only the server block whose server_name exactly matches
// the requested domain. Other sites and server blocks are left byte-for-byte unchanged.
func buildNginxSSLConfig(original []byte, domain, certPath, keyPath string) ([]byte, error) {
	config := string(original)
	var selected *textRange
	for _, blockRange := range nginxServerBlocks(config) {
		block := config[blockRange.start:blockRange.end]
		names := nginxServerName.FindAllStringSubmatch(block, -1)
		for _, name := range names {
			if len(name) > 1 && exactDomainInList(name[1], domain) {
				if selected != nil {
					return nil, fmt.Errorf("multiple Nginx server blocks match %s", domain)
				}
				copy := blockRange
				selected = &copy
				break
			}
		}
	}
	if selected == nil {
		return nil, fmt.Errorf("Nginx server block for %s was not found", domain)
	}

	block := config[selected.start:selected.end]
	hasCert := nginxCertLine.MatchString(block)
	hasKey := nginxKeyLine.MatchString(block)
	if hasCert != hasKey {
		return nil, fmt.Errorf("Nginx server block contains an incomplete certificate configuration")
	}
	if hasCert {
		block = nginxCertLine.ReplaceAllStringFunc(block, func(line string) string {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			return indent + "ssl_certificate " + certPath + ";"
		})
		block = nginxKeyLine.ReplaceAllStringFunc(block, func(line string) string {
			indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
			return indent + "ssl_certificate_key " + keyPath + ";"
		})
	} else {
		loc := nginxServerName.FindStringIndex(block)
		if loc == nil {
			return nil, fmt.Errorf("Nginx server block for %s has no server_name directive", domain)
		}
		insert := "\n    listen 443 ssl;\n    ssl_certificate " + certPath +
			";\n    ssl_certificate_key " + keyPath + ";\n    ssl_protocols TLSv1.2 TLSv1.3;"
		block = block[:loc[1]] + insert + block[loc[1]:]
	}
	return []byte(config[:selected.start] + block + config[selected.end:]), nil
}

func sslVHostPaths(isApache bool, domain, preferred string) []string {
	paths := make([]string, 0, 3)
	if preferred != "" {
		paths = append(paths, preferred)
	}
	if isApache {
		paths = append(paths, "/etc/apache2/sites-available/"+domain+".conf", "/etc/httpd/conf.d/"+domain+".conf")
	} else {
		paths = append(paths, "/etc/nginx/sites-available/"+domain+".conf", "/etc/nginx/conf.d/"+domain+".conf")
	}
	seen := make(map[string]struct{}, len(paths))
	unique := paths[:0]
	for _, candidate := range paths {
		if _, ok := seen[candidate]; ok {
			continue
		}
		seen[candidate] = struct{}{}
		unique = append(unique, candidate)
	}
	return unique
}

type sslVHostRemote interface {
	ReadFile(ctx context.Context, remotePath string) ([]byte, error)
	WriteFile(ctx context.Context, remotePath string, content []byte, mode os.FileMode) error
	RunSudo(ctx context.Context, command string) ([]byte, []byte, int, error)
}

type sshSSLVHostRemote struct {
	client *ssh.SSHClient
}

func (r sshSSLVHostRemote) ReadFile(ctx context.Context, remotePath string) ([]byte, error) {
	return r.client.ReadFile(ctx, remotePath)
}

func (r sshSSLVHostRemote) WriteFile(ctx context.Context, remotePath string, content []byte, mode os.FileMode) error {
	return r.client.WriteFile(ctx, remotePath, content, mode)
}

func (r sshSSLVHostRemote) RunSudo(ctx context.Context, command string) ([]byte, []byte, int, error) {
	return r.client.NewCommand(command).WithSudo().Exec(ctx)
}

func runSSLCommand(ctx context.Context, client sslVHostRemote, label, command string) error {
	stdout, stderr, code, err := client.RunSudo(ctx, command)
	if err != nil {
		return fmt.Errorf("%s failed (exit %d): %s %s: %w", label, code,
			strings.TrimSpace(string(stdout)), strings.TrimSpace(string(stderr)), err)
	}
	if code != 0 {
		return fmt.Errorf("%s failed (exit %d): %s %s", label, code,
			strings.TrimSpace(string(stdout)), strings.TrimSpace(string(stderr)))
	}
	return nil
}

func sslConfigTestCommand(isApache bool) string {
	if isApache {
		return `if command -v apache2ctl >/dev/null 2>&1; then apache2ctl configtest; elif command -v apachectl >/dev/null 2>&1; then apachectl configtest; elif command -v httpd >/dev/null 2>&1; then httpd -t; else echo "Apache configtest command not found" >&2; exit 127; fi`
	}
	return "nginx -t"
}

func sslReloadCommand(isApache bool) string {
	if isApache {
		return `if systemctl is-active --quiet apache2; then systemctl reload apache2; elif systemctl is-active --quiet httpd; then systemctl reload httpd; else echo "No active Apache systemd service found" >&2; exit 1; fi`
	}
	return "systemctl reload nginx"
}

func validateAndReloadSSLConfig(ctx context.Context, client sslVHostRemote, isApache bool) error {
	if err := runSSLCommand(ctx, client, "web server configuration test", sslConfigTestCommand(isApache)); err != nil {
		return err
	}
	return runSSLCommand(ctx, client, "web server reload", sslReloadCommand(isApache))
}

func applySSLVHost(ctx context.Context, client sslVHostRemote, isApache bool, domain, certPath, keyPath, preferredPath string) (func() error, error) {
	var vhostPath string
	var original []byte
	var readErr error
	for _, candidate := range sslVHostPaths(isApache, domain, preferredPath) {
		data, err := client.ReadFile(ctx, candidate)
		if err == nil {
			vhostPath, original = candidate, data
			break
		}
		readErr = err
	}
	if vhostPath == "" {
		return nil, fmt.Errorf("could not read an existing %s vhost for %s: %w",
			map[bool]string{true: "Apache", false: "Nginx"}[isApache], domain, readErr)
	}
	var updated []byte
	var err error
	if isApache {
		updated, err = buildApacheSSLConfig(original, domain, certPath, keyPath)
	} else {
		updated, err = buildNginxSSLConfig(original, domain, certPath, keyPath)
	}
	if err != nil {
		return nil, err
	}

	rollback := func() error {
		rollbackCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := client.WriteFile(rollbackCtx, vhostPath, original, 0644); err != nil {
			return fmt.Errorf("restore original vhost %s: %w", vhostPath, err)
		}
		if err := validateAndReloadSSLConfig(rollbackCtx, client, isApache); err != nil {
			return fmt.Errorf("original vhost was restored but validation/reload failed: %w", err)
		}
		return nil
	}

	backupPath := vhostPath + ".pre-ssl-" + time.Now().UTC().Format("20060102T150405.000000000")
	if err := client.WriteFile(ctx, backupPath, original, 0644); err != nil {
		return nil, fmt.Errorf("create SSL configuration backup %s: %w", backupPath, err)
	}
	if err := client.WriteFile(ctx, vhostPath, updated, 0644); err != nil {
		if rollbackErr := rollback(); rollbackErr != nil {
			return nil, fmt.Errorf("write updated vhost: %v; rollback failed: %w", err, rollbackErr)
		}
		return nil, fmt.Errorf("write updated vhost: %w", err)
	}
	if err := validateAndReloadSSLConfig(ctx, client, isApache); err != nil {
		if rollbackErr := rollback(); rollbackErr != nil {
			return nil, fmt.Errorf("%v; rollback failed: %w", err, rollbackErr)
		}
		return nil, err
	}
	return rollback, nil
}
