package backup

import (
	"context"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"tamestack/internal/ssh"
)

var systemPrefixes = []string{
	"etc/",
	"/etc/",
	"bin/",
	"/bin/",
	"sbin/",
	"/sbin/",
	"usr/bin/",
	"/usr/bin/",
	"usr/sbin/",
	"/usr/sbin/",
	"usr/lib/",
	"/usr/lib/",
	"lib/",
	"/lib/",
	"lib64/",
	"/lib64/",
	"boot/",
	"/boot/",
	"root/",
	"/root/",
	"dev/",
	"/dev/",
	"proc/",
	"/proc/",
	"sys/",
	"/sys/",
}

// DetectDangerousPaths inspects a list of file paths from an archive and flags system critical paths.
func DetectDangerousPaths(entries []string) []string {
	var dangerous []string
	for _, entry := range entries {
		clean := strings.TrimSpace(entry)
		if clean == "" || clean == "." || clean == "./" {
			continue
		}
		// Path traversal check.
		if strings.Contains(clean, "..") {
			dangerous = append(dangerous, clean+" (path traversal)")
			continue
		}

		// Exact matches for critical files.
		trimmedLeading := strings.TrimPrefix(clean, "/")
		trimmedLeading = strings.TrimPrefix(trimmedLeading, "./")
		if trimmedLeading == "etc/passwd" || trimmedLeading == "etc/shadow" || trimmedLeading == "etc/sudoers" ||
			trimmedLeading == "etc/crontab" || trimmedLeading == "etc/fstab" {
			dangerous = append(dangerous, clean)
			continue
		}

		// Prefix checks
		for _, prefix := range systemPrefixes {
			if strings.HasPrefix(clean, prefix) || strings.HasPrefix(trimmedLeading, strings.TrimPrefix(prefix, "/")) {
				dangerous = append(dangerous, clean)
				break
			}
		}
	}
	return dangerous
}

// ValidateRestoreDestination prevents an ordinary site/file restore from writing
// into system configuration and executable trees. The explicit system-restore
// approval is required to bypass this policy.
func ValidateRestoreDestination(destination string, allowSystemPaths bool) error {
	if err := ssh.ValidateRemotePath(destination, false); err != nil {
		return err
	}
	if allowSystemPaths {
		return nil
	}
	clean := path.Clean(destination)
	blockedRoots := []string{
		"/etc", "/bin", "/sbin", "/usr", "/lib", "/lib64", "/boot",
		"/root", "/home", "/dev", "/proc", "/sys",
		"/var/lib", "/var/log", "/var/spool", "/var/cache",
	}
	for _, root := range blockedRoots {
		if clean == root || strings.HasPrefix(clean, root+"/") {
			return fmt.Errorf("restore destination %s is a protected system path; explicit system restore approval is required", clean)
		}
	}
	return nil
}

// CheckArchiveIntegrity checks if the remote archive can be unpacked without corruption.
func CheckArchiveIntegrity(ctx context.Context, client *ssh.SSHClient, remotePath string) error {
	escaped := ssh.ShellEscape(remotePath)
	var cmd string
	if strings.HasSuffix(remotePath, ".tar.gz") || strings.HasSuffix(remotePath, ".tgz") {
		cmd = fmt.Sprintf("gzip -t %s && tar -tzf %s >/dev/null", escaped, escaped)
	} else if strings.HasSuffix(remotePath, ".sql.gz") || strings.HasSuffix(remotePath, ".gz") {
		cmd = fmt.Sprintf("gzip -t %s", escaped)
	} else {
		cmd = fmt.Sprintf("test -s %s", escaped)
	}

	stdout, stderr, code, err := client.NewCommand(cmd).WithSudo().Exec(ctx)
	if err != nil || code != 0 {
		return fmt.Errorf("archive integrity check failed: %s %s (code %d, err %v)", string(stdout), string(stderr), code, err)
	}
	return nil
}

func archiveTypeForPath(remotePath string) (string, error) {
	switch {
	case strings.HasSuffix(remotePath, ".tar.gz"), strings.HasSuffix(remotePath, ".tgz"):
		return "tar.gz", nil
	case strings.HasSuffix(remotePath, ".sql.gz"):
		return "sql.gz", nil
	default:
		return "", fmt.Errorf("unsupported backup archive format: %s", remotePath)
	}
}

func parseArchiveSize(output string, exitCode int, commandErr error) (int64, error) {
	if commandErr != nil {
		return 0, fmt.Errorf("failed to read archive size: %w", commandErr)
	}
	if exitCode != 0 {
		return 0, fmt.Errorf("failed to read archive size (exit %d): %s", exitCode, strings.TrimSpace(output))
	}
	size, err := strconv.ParseInt(strings.TrimSpace(output), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid archive size %q: %w", strings.TrimSpace(output), err)
	}
	if size <= 0 {
		return 0, fmt.Errorf("archive size must be greater than zero, got %d", size)
	}
	return size, nil
}

// InspectArchive reads remote archive metadata and inspects contents for dangerous files.
func InspectArchive(ctx context.Context, client *ssh.SSHClient, remotePath string) (*ArchiveInspectionResult, error) {
	if err := ssh.ValidateRemotePath(remotePath, false); err != nil {
		return nil, fmt.Errorf("invalid archive path: %w", err)
	}
	archiveType, err := archiveTypeForPath(remotePath)
	if err != nil {
		return nil, err
	}
	escaped := ssh.ShellEscape(remotePath)
	res := &ArchiveInspectionResult{
		FilePath:    remotePath,
		ArchiveType: archiveType,
		InspectedAt: time.Now(),
	}

	sizeOut, sizeStderr, sizeCode, sizeErr := client.NewCommand(fmt.Sprintf("stat -c %%s %s 2>&1", escaped)).WithSudo().Exec(ctx)
	sizeBytes, err := parseArchiveSize(string(sizeOut)+" "+string(sizeStderr), sizeCode, sizeErr)
	if err != nil {
		return nil, err
	}
	res.SizeBytes = sizeBytes

	if archiveType == "sql.gz" {
		res.ContainsDBDump = true
		res.DBDumpName = path.Base(remotePath)
	}

	if err := CheckArchiveIntegrity(ctx, client, remotePath); err != nil {
		res.IntegrityPassed = false
		res.ErrorMessage = err.Error()
		return res, nil
	}
	res.IntegrityPassed = true

	if res.ArchiveType == "tar.gz" {
		// Scan every member remotely, but return only bounded samples and findings
		// so a very large archive cannot exhaust the desktop application's memory.
		listCmd := fmt.Sprintf(`set -o pipefail
tar --quoting-style=escape -tzf %s | awk '
function bad(p, q, n, a, i) {
    q = p
    sub(/^\.\//, "", q)
    if (q ~ /^\//) return 1
    n = split(q, a, "/")
    for (i = 1; i <= n; i++) if (a[i] == "..") return 1
    return (a[1] == "etc" || a[1] == "bin" || a[1] == "sbin" ||
            a[1] == "usr" || a[1] == "lib" || a[1] == "lib64" ||
            a[1] == "boot" || a[1] == "root" || a[1] == "home" ||
            a[1] == "dev" || a[1] == "proc" || a[1] == "sys")
}
{
    if (NR <= 500) print "ENTRY:" $0
    if (bad($0)) {
        dangerous++
        if (dangerous <= 500) print "DANGER:" $0
    }
    q = $0
    sub(/^\.\//, "", q)
    traversal = (q ~ /^\//)
    n = split(q, parts, "/")
    for (i = 1; i <= n; i++) if (parts[i] == "..") traversal = 1
    if (traversal) {
        unsafe_paths++
        if (unsafe_paths <= 50) print "UNSAFE_PATH:" $0
    }
    if (!sqlFound && $0 ~ /\.sql$/) {
        print "SQL:" $0
        sqlFound = 1
    }
}
END {
    print "TOTAL:" NR
    print "DANGER_TOTAL:" dangerous
    print "UNSAFE_PATH_TOTAL:" unsafe_paths
}'`, escaped)
		out, stderr, code, err := client.NewCommand(listCmd).WithSudo().Exec(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to list archive contents: %s: %w", strings.TrimSpace(string(stderr)), err)
		}
		if code != 0 {
			return nil, fmt.Errorf("failed to list archive contents (exit %d): %s", code, strings.TrimSpace(string(stderr)))
		}

		var entries []string
		totalSeen := false
		dangerTotalSeen := false
		unsafePathTotalSeen := false
		for _, line := range strings.Split(string(out), "\n") {
			switch {
			case strings.HasPrefix(line, "ENTRY:"):
				entries = append(entries, strings.TrimPrefix(line, "ENTRY:"))
			case strings.HasPrefix(line, "DANGER:"):
				res.DangerousPaths = append(res.DangerousPaths, strings.TrimPrefix(line, "DANGER:"))
			case strings.HasPrefix(line, "UNSAFE_PATH:"):
				res.UnsafePathDetails = append(res.UnsafePathDetails, strings.TrimPrefix(line, "UNSAFE_PATH:"))
			case strings.HasPrefix(line, "SQL:"):
				res.ContainsDBDump = true
				res.DBDumpName = strings.TrimPrefix(line, "SQL:")
			case strings.HasPrefix(line, "TOTAL:"):
				count, parseErr := strconv.Atoi(strings.TrimPrefix(line, "TOTAL:"))
				if parseErr != nil || count < 0 {
					return nil, fmt.Errorf("invalid archive entry count %q", strings.TrimPrefix(line, "TOTAL:"))
				}
				res.TotalEntries = count
				totalSeen = true
			case strings.HasPrefix(line, "UNSAFE_PATH_TOTAL:"):
				count, parseErr := strconv.Atoi(strings.TrimPrefix(line, "UNSAFE_PATH_TOTAL:"))
				if parseErr != nil || count < 0 {
					return nil, fmt.Errorf("invalid unsafe archive path count %q", strings.TrimPrefix(line, "UNSAFE_PATH_TOTAL:"))
				}
				res.UnsafePaths = count > 0
				unsafePathTotalSeen = true
			case strings.HasPrefix(line, "DANGER_TOTAL:"):
				count, parseErr := strconv.Atoi(strings.TrimPrefix(line, "DANGER_TOTAL:"))
				if parseErr != nil || count < 0 {
					return nil, fmt.Errorf("invalid dangerous archive entry count %q", strings.TrimPrefix(line, "DANGER_TOTAL:"))
				}
				if count > 0 {
					res.HasSystemPaths = true
				}
				dangerTotalSeen = true
			}
		}
		if !totalSeen || !dangerTotalSeen || !unsafePathTotalSeen {
			return nil, fmt.Errorf("archive listing did not return complete entry counters")
		}
		if res.TotalEntries == 0 {
			return nil, fmt.Errorf("archive contains no entries")
		}
		if len(entries) > 50 {
			res.SampleEntries = entries[:50]
		} else {
			res.SampleEntries = entries
		}

		// Symlink and hardlink entries can escape the extraction directory even
		// when their archive member names are relative and otherwise harmless.
		// Reject every symlink, hardlink and special tar entry regardless of
		// AllowSystemPaths. That option is only for explicit restoration of
		// system paths; it must never authorize links or device nodes.
		linkCmd := fmt.Sprintf(`set -o pipefail
tar --quoting-style=escape -tvzf %s | awk '
substr($0,1,1) ~ /[lhpcbs]/ {
    total++
    if (total <= 50) print "UNSAFE:" $0
}
END { print "UNSAFE_TOTAL:" total }
'`, escaped)
		linkOut, linkErrOut, linkCode, linkErr := client.NewCommand(linkCmd).WithSudo().Exec(ctx)
		if linkErr != nil {
			return nil, fmt.Errorf("failed to inspect archive links and special entries: %s: %w", strings.TrimSpace(string(linkErrOut)), linkErr)
		}
		if linkCode != 0 {
			return nil, fmt.Errorf("failed to inspect archive links and special entries (exit %d): %s", linkCode, strings.TrimSpace(string(linkErrOut)))
		}
		unsafeCountSeen := false
		for _, line := range strings.Split(string(linkOut), "\n") {
			switch {
			case strings.HasPrefix(line, "UNSAFE:"):
				res.UnsafeEntryDetails = append(res.UnsafeEntryDetails, strings.TrimPrefix(line, "UNSAFE:"))
			case strings.HasPrefix(line, "UNSAFE_TOTAL:"):
				count, parseErr := strconv.Atoi(strings.TrimPrefix(line, "UNSAFE_TOTAL:"))
				if parseErr != nil || count < 0 {
					return nil, fmt.Errorf("invalid unsafe archive entry count %q", strings.TrimPrefix(line, "UNSAFE_TOTAL:"))
				}
				res.UnsafeEntries = count > 0
				unsafeCountSeen = true
			}
		}
		if !unsafeCountSeen {
			return nil, fmt.Errorf("archive link inspection did not return an entry count")
		}
		if res.UnsafeEntries {
			res.HasSystemPaths = true
			for _, line := range res.UnsafeEntryDetails {
				res.DangerousPaths = append(res.DangerousPaths, "unsafe archive entry: "+line)
			}
		}

		// DetectDangerousPaths remains a defence-in-depth check for the returned sample.
		res.DangerousPaths = append(res.DangerousPaths, DetectDangerousPaths(entries)...)
		if len(res.DangerousPaths) > 0 {
			res.HasSystemPaths = true
		}

		// Suggest extraction root.
		if len(entries) > 0 {
			first := entries[0]
			if strings.HasPrefix(first, "var/www/") || strings.HasPrefix(first, "./var/www/") {
				parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(first, "./"), "var/www/"), "/")
				if len(parts) > 0 && parts[0] != "" {
					res.SuggestedRoot = "/var/www/" + parts[0]
				}
			}
		}
	}

	return res, nil
}
