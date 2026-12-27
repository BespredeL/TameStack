package security

import (
	"regexp"
	"testing"

	"tamestack/internal/db"
)

func TestValidateSafeFilePath(t *testing.T) {
	// Valid paths
	if err := validateSafeFilePath("/var/www/site/index.php"); err != nil {
		t.Fatalf("expected valid path, got err: %v", err)
	}
	if err := validateSafeFilePath("/home/user/public_html/app.js"); err != nil {
		t.Fatalf("expected valid path, got err: %v", err)
	}

	// Invalid dangerous paths.
	if err := validateSafeFilePath("/"); err == nil {
		t.Fatal("expected error for root '/'")
	}
	if err := validateSafeFilePath("/etc"); err == nil {
		t.Fatal("expected error for '/etc'")
	}
	if err := validateSafeFilePath("/var/www/../etc/passwd"); err == nil {
		t.Fatal("expected error for path with '..'")
	}
	if err := validateSafeFilePath("relative/path.php"); err == nil {
		t.Fatal("expected error for non-absolute path")
	}
}

func TestIsUnderUploadDir(t *testing.T) {
	if !isUnderUploadDir("/var/www/site/wp-content/uploads/2026/shell.php") {
		t.Fatal("expected true for uploads directory")
	}
	if !isUnderUploadDir("/var/www/site/public/images/avatar.jpg") {
		t.Fatal("expected true for images directory")
	}
	if isUnderUploadDir("/var/www/site/app/Http/Controllers/UserController.php") {
		t.Fatal("expected false for standard app directory")
	}
}

func TestIsPathExcluded(t *testing.T) {
	exclusions := []*db.FileSecurityExclusionRecord{
		{Pattern: "*/cache/*"},
		{Pattern: "*.log"},
		{Pattern: "/var/www/site/vendor/*"},
		{Pattern: "/var/www/site/storage/app/*"},
		{Pattern: "/var/www/site/public/robots.txt"},
	}

	if !isPathExcluded("/var/www/site/storage/cache/data.tmp", exclusions) {
		t.Fatal("expected true for cache exclusion")
	}
	if !isPathExcluded("/var/www/site/debug.log", exclusions) {
		t.Fatal("expected true for *.log exclusion")
	}
	if !isPathExcluded("/var/www/site/storage/app/subfolder/file.json", exclusions) {
		t.Fatal("expected true for nested path inside /* directory wildcard")
	}
	if !isPathExcluded("/var/www/site/public/robots.txt", exclusions) {
		t.Fatal("expected true for exact file match")
	}
	if isPathExcluded("/var/www/site/public/index.php", exclusions) {
		t.Fatal("expected false for index.php")
	}
}

func TestFormatByteSize(t *testing.T) {
	if s := formatByteSize(500); s != "500 B" {
		t.Fatalf("expected '500 B', got '%s'", s)
	}
	if s := formatByteSize(2048); s != "2.0 KB" {
		t.Fatalf("expected '2.0 KB', got '%s'", s)
	}
	if s := formatByteSize(10485760); s != "10.0 MB" {
		t.Fatalf("expected '10.0 MB', got '%s'", s)
	}
}

func TestCustomSignatureValidation(t *testing.T) {
	svc := &Service{}

	// Missing name
	_, err := svc.SaveFileSignature(nil, FileSecuritySignature{Pattern: "test"})
	if err == nil {
		t.Fatal("expected error on empty name")
	}

	// Missing pattern
	_, err = svc.SaveFileSignature(nil, FileSecuritySignature{Name: "Rule 1", Pattern: ""})
	if err == nil {
		t.Fatal("expected error on empty pattern")
	}

	// Invalid regex
	_, err = svc.SaveFileSignature(nil, FileSecuritySignature{Name: "Rule 1", Pattern: "[a-z"})
	if err == nil {
		t.Fatal("expected error on unclosed regex bracket")
	}
}

func TestWebshellRegexPatternCompilesAndMatches(t *testing.T) {
	re, err := regexp.Compile("(?i)" + webshellRegexPattern)
	if err != nil {
		t.Fatalf("webshellRegexPattern failed to compile: %v", err)
	}
	samples := []string{
		`eval(base64_decode($_POST['x']))`,
		`eval(hex2bin($payload))`,
		`call_user_func($_POST['fn'], $_GET['arg'])`,
		`auto_prepend_file = /tmp/shell.php`,
		`preg_replace('/.*/e', $_POST['x'], 'y')`,
	}
	for _, s := range samples {
		if !re.MatchString(s) {
			t.Errorf("expected webshellRegexPattern to match %q", s)
		}
	}
	if re.MatchString(`echo "Hello World";`) {
		t.Errorf("did not expect webshellRegexPattern to match benign PHP")
	}
}

func TestIsAllowedQuarantinePath(t *testing.T) {
	allowed := []string{
		"/var/tmp/.tamestack_quarantine/file.php",
		"/var/lib/TameStack/quarantine/server-id/file.php",
	}
	for _, p := range allowed {
		if !isAllowedQuarantinePath(p) {
			t.Errorf("expected quarantine path %q to be allowed", p)
		}
	}

	rejected := []string{
		"",
		"relative/file.php",
		"/var/tmp/.tamestack_quarantine",
		"/var/tmp/.tamestack_quarantine/../outside.php",
		"/var/tmp/.tamestack_quarantine-old/file.php",
		"/var/lib/TameStack/quarantine/../outside.php",
		"/etc/passwd",
	}
	for _, p := range rejected {
		if isAllowedQuarantinePath(p) {
			t.Errorf("expected quarantine path %q to be rejected", p)
		}
	}
}

func TestParseGrepHitKeepsColonInPath(t *testing.T) {
	path, line, snippet, ok := parseGrepHit("/var/www/site/a:b.php:12:eval(base64_decode($x))")
	if !ok || path != "/var/www/site/a:b.php" || line != "12" || snippet != "eval(base64_decode($x))" {
		t.Fatalf("unexpected grep parse: %q %q %q %v", path, line, snippet, ok)
	}
}

func TestValidateSafeFilePathAllowsDotsInsideNames(t *testing.T) {
	for _, path := range []string{"/var/www/site/.well-known/acme-challenge", "/var/www/site/release..old.php"} {
		if err := validateSafeFilePath(path); err != nil {
			t.Errorf("expected %q to be accepted: %v", path, err)
		}
	}
	for _, path := range []string{"/var/www/site/../etc/passwd", "/var/www/site/./index.php", "relative/file.php", "/etc/ssh/sshd_config"} {
		if err := validateSafeFilePath(path); err == nil {
			t.Errorf("expected %q to be rejected", path)
		}
	}
}
