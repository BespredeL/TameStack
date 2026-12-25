package database

import (
	"strings"
	"testing"
)

func TestBuildMySQLBackupScriptPreservesDetectedClientOptions(t *testing.T) {
	script, requiresSudo, err := buildMySQLBackupScript(
		"sudo -n mysql --defaults-file=/etc/mysql/debian.cnf",
		"app_db",
		"/var/backups/app_db.sql.gz",
	)
	if err != nil {
		t.Fatalf("build backup script: %v", err)
	}
	if !requiresSudo {
		t.Fatal("expected detected sudo requirement to be preserved")
	}
	for _, want := range []string{
		"'mysqldump'",
		"'--defaults-file=/etc/mysql/debian.cnf'",
		"'app_db'",
		"set -eu",
		"gzip -c",
		"mv --",
		"tmp=$(mktemp",
		"compressed=$(mktemp",
		"trap cleanup EXIT",
		"trap 'exit 130' INT",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("backup script does not contain %q: %s", want, script)
		}
	}
	if strings.Contains(script, "sudo ") || strings.Contains(script, "run_sudo ") {
		t.Fatalf("sudo wrapper should be applied by CommandBuilder, not embedded: %s", script)
	}
}

func TestBuildMySQLBackupScriptUsesMariaDBDumpClient(t *testing.T) {
	script, requiresSudo, err := buildMySQLBackupScript(
		"mariadb --defaults-extra-file=/tmp/.my.cnf",
		"inventory",
		"/var/backups/inventory.sql.gz",
	)
	if err != nil {
		t.Fatalf("build backup script: %v", err)
	}
	if requiresSudo {
		t.Fatal("did not expect sudo")
	}
	if !strings.Contains(script, "'mariadb-dump'") ||
		!strings.Contains(script, "'--defaults-extra-file=/tmp/.my.cnf'") {
		t.Fatalf("MariaDB command or defaults options were not preserved: %s", script)
	}
}

func TestBuildMySQLBackupScriptRejectsUnsafeInputs(t *testing.T) {
	cases := []struct {
		name, database, path string
	}{
		{"shell injection in database", "app; touch /tmp/pwned", "/var/backups/app.gz"},
		{"relative backup path", "app", "backups/app.gz"},
		{"parent traversal", "app", "/var/backups/../etc/app.gz"},
		{"unsupported client", "app", "/var/backups/app.gz"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := "mysql"
			if tc.name == "unsupported client" {
				client = "mysql-wrapper"
			}
			if _, _, err := buildMySQLBackupScript(client, tc.database, tc.path); err == nil {
				t.Fatal("expected input to be rejected")
			}
		})
	}
}

func TestBuildMySQLDumpCommandPreservesAuthAndSupportsAllDatabases(t *testing.T) {
	command, requiresSudo, err := BuildMySQLDumpCommand("run_sudo mysql --defaults-extra-file=/tmp/.my.cnf", "", true)
	if err != nil {
		t.Fatalf("build dump command: %v", err)
	}
	if !requiresSudo {
		t.Fatal("expected run_sudo requirement to be preserved")
	}
	for _, want := range []string{"'mysqldump'", "'--defaults-extra-file=/tmp/.my.cnf'", "--all-databases", "--single-transaction", "--routines"} {
		if !strings.Contains(command, want) {
			t.Errorf("dump command missing %q: %s", want, command)
		}
	}
	if strings.Contains(command, "run_sudo") || strings.Contains(command, "mysql ") {
		t.Fatalf("dump command should contain the executable only, got %s", command)
	}
}

func TestBuildMySQLDumpCommandRejectsUnsafeDatabase(t *testing.T) {
	if _, _, err := BuildMySQLDumpCommand("mysql", "app;id", false); err == nil {
		t.Fatal("expected unsafe database name to be rejected")
	}
}

func TestBuildMySQLClientCommandPreservesAuthOptions(t *testing.T) {
	command, requiresSudo, err := BuildMySQLClientCommand("run_sudo mariadb --defaults-extra-file=/tmp/.my.cnf")
	if err != nil {
		t.Fatalf("build client command: %v", err)
	}
	if !requiresSudo {
		t.Fatal("expected sudo wrapper to be detected")
	}
	for _, want := range []string{"'mariadb'", "'--defaults-extra-file=/tmp/.my.cnf'"} {
		if !strings.Contains(command, want) {
			t.Errorf("client command missing %q: %s", want, command)
		}
	}
	if strings.Contains(command, "run_sudo") || strings.Contains(command, "sudo ") {
		t.Fatalf("sudo wrapper must not be embedded in the command: %s", command)
	}
}

func TestBuildMySQLClientCommandRejectsUnsupportedExecutable(t *testing.T) {
	if _, _, err := BuildMySQLClientCommand("mysql-wrapper --defaults-file=/tmp/.my.cnf"); err == nil {
		t.Fatal("expected unsupported client to be rejected")
	}
}
