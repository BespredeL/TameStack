package database

import (
	"fmt"
	"strings"

	"tamestack/internal/ssh"
)

// BuildMySQLClientCommand converts a detected MySQL/MariaDB client invocation
// into an escaped command without sudo wrappers. The caller can elevate the
// enclosing operation once and keep authentication options intact.
func BuildMySQLClientCommand(mysqlCommand string) (string, bool, error) {
	fields := strings.Fields(mysqlCommand)
	if len(fields) == 0 {
		return "", false, fmt.Errorf("empty MySQL client command")
	}

	requiresSudo := false
	for len(fields) > 0 {
		switch fields[0] {
		case "sudo", "run_sudo":
			requiresSudo = true
			fields = fields[1:]
		case "-n", "-H":
			fields = fields[1:]
		default:
			goto commandReady
		}
	}

commandReady:
	if len(fields) == 0 {
		return "", false, fmt.Errorf("missing MySQL client executable")
	}
	if fields[0] != "mysql" && fields[0] != "mariadb" {
		return "", false, fmt.Errorf("unsupported MySQL client command %q", fields[0])
	}
	args := make([]string, 0, len(fields))
	for _, field := range fields {
		args = append(args, ssh.ShellEscape(field))
	}
	return strings.Join(args, " "), requiresSudo, nil
}

// BuildMySQLDumpCommand converts the detected mysql/mariadb client invocation
// into a safely escaped dump command while preserving authentication options.
func BuildMySQLDumpCommand(mysqlCommand, databaseName string, allDatabases bool) (string, bool, error) {
	if !allDatabases {
		if err := ssh.ValidateIdent(databaseName, "database name"); err != nil {
			return "", false, err
		}
	}

	fields := strings.Fields(mysqlCommand)
	if len(fields) == 0 {
		return "", false, fmt.Errorf("empty MySQL client command")
	}

	requiresSudo := false
	for len(fields) > 0 {
		switch fields[0] {
		case "sudo", "run_sudo":
			requiresSudo = true
			fields = fields[1:]
		case "-n", "-H":
			fields = fields[1:]
		default:
			goto commandReady
		}
	}

commandReady:
	if len(fields) == 0 {
		return "", false, fmt.Errorf("missing MySQL client executable")
	}

	switch fields[0] {
	case "mysql":
		fields[0] = "mysqldump"
	case "mariadb":
		fields[0] = "mariadb-dump"
	default:
		return "", false, fmt.Errorf("unsupported MySQL client command %q", fields[0])
	}

	args := make([]string, 0, len(fields)+6)
	for _, field := range fields {
		args = append(args, ssh.ShellEscape(field))
	}
	args = append(args, "--single-transaction", "--quick", "--routines", "--triggers")
	if allDatabases {
		args = append(args, "--all-databases")
	} else {
		args = append(args, ssh.ShellEscape(databaseName))
	}
	return strings.Join(args, " "), requiresSudo, nil
}

// buildMySQLBackupScript derives the matching dump client from the client
// command selected by detect_mysql_client.sh. The returned script uses a
// temporary dump, compresses it only after mysqldump succeeds, and publishes
// the final filename only after every step has completed.
func buildMySQLBackupScript(mysqlCommand, databaseName, backupFile string) (string, bool, error) {
	if err := ssh.ValidateIdent(databaseName, "database name"); err != nil {
		return "", false, err
	}
	if err := ssh.ValidateRemotePath(backupFile, false); err != nil {
		return "", false, err
	}

	dumpCommand, requiresSudo, err := BuildMySQLDumpCommand(mysqlCommand, databaseName, false)
	if err != nil {
		return "", false, err
	}

	finalPath := ssh.ShellEscape(backupFile)
	tempTemplate := ssh.ShellEscape(backupFile + ".partial.XXXXXX")
	compressedTemplate := ssh.ShellEscape(backupFile + ".partial.gz.XXXXXX")
	command := dumpCommand
	script := fmt.Sprintf(`set -eu
tmp=$(mktemp %s)
compressed=""
cleanup() {
    [ -z "$tmp" ] || rm -f -- "$tmp"
    [ -z "$compressed" ] || rm -f -- "$compressed"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
compressed=$(mktemp %s)
%s > "$tmp"
test -s "$tmp"
gzip -c "$tmp" > "$compressed"
gzip -t "$compressed"
mv -- "$compressed" %s
compressed=""
rm -f -- "$tmp"
tmp=""
trap - EXIT HUP INT TERM
`, tempTemplate, compressedTemplate, command, finalPath)

	return script, requiresSudo, nil
}
