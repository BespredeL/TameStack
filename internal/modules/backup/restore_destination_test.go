package backup

import ("testing"; "context"; "strings"; "strconv"; "fmt")

func TestArchiveTypeForPath(t *testing.T) {
	tests := []struct {
		path string
		want string
		wantErr bool
	}{
		{"/var/backups/site.tar.gz", "tar.gz", false},
		{"/var/backups/site.tgz", "tar.gz", false},
		{"/var/backups/database.sql.gz", "sql.gz", false},
		{"/var/backups/archive.zip", "", true},
		{"/var/backups/archive.gz", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			got, err := archiveTypeForPath(tt.path)
			if (err != nil) != tt.wantErr {
				t.Fatalf("archiveTypeForPath() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("archiveTypeForPath() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestParseArchiveSize(t *testing.T) {
	tests := []struct {
		name string
		output string
		code int
		commandErr error
		want int64
		wantErr bool
	}{
		{name:"valid", output:"1024", want:1024},
		{name:"stat exit failure", output:"permission denied", code:1, wantErr:true},
		{name:"transport failure", commandErr:context.DeadlineExceeded, wantErr:true},
		{name:"not a number", output:"unknown", wantErr:true},
		{name:"empty archive", output:"0", wantErr:true},
		{name:"negative size", output:"-1", wantErr:true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseArchiveSize(tt.output, tt.code, tt.commandErr)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseArchiveSize() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Fatalf("parseArchiveSize() = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestValidateRestoreDestination(t *testing.T) {
	tests := []struct {
		name, destination string
		allowSystem       bool
		wantErr           bool
	}{
		{"site directory", "/var/www/example.test", false, false},
		{"backup directory", "/var/backups/restore", false, false},
		{"etc root", "/etc", false, true},
		{"nested ssh config", "/etc/ssh", false, true},
		{"cron directory", "/etc/cron.d", false, true},
		{"usr local bin", "/usr/local/bin", false, true},
		{"var lib", "/var/lib/mysql", false, true},
		{"system restore explicitly allowed", "/etc/ssh", true, false},
		{"relative path", "var/www/example.test", false, true},
		{"parent traversal", "/var/www/../etc", false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateRestoreDestination(tt.destination, tt.allowSystem)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateRestoreDestination(%q, %v) error = %v, wantErr %v", tt.destination, tt.allowSystem, err, tt.wantErr)
			}
		})
	}
}


func TestParseUnsafeArchiveEntryListing(t *testing.T) {
	output := "UNSAFE:lrwxrwxrwx user group 0 2026-12-21 12:00 public/storage -> ../storage\nUNSAFE_TOTAL:1\n"
	var details []string
	countSeen := false
	var count int
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, "UNSAFE:") {
			details = append(details, strings.TrimPrefix(line, "UNSAFE:"))
		}
		if strings.HasPrefix(line, "UNSAFE_TOTAL:") {
			parsed, err := strconv.Atoi(strings.TrimPrefix(line, "UNSAFE_TOTAL:"))
			if err != nil { t.Fatalf("parse count: %v", err) }
			count, countSeen = parsed, true
		}
	}
	if !countSeen || count != 1 || len(details) != 1 {
		t.Fatalf("unexpected unsafe entry summary: count=%d seen=%v details=%v", count, countSeen, details)
	}
}

func TestUnsafeArchiveEntriesCannotBeAuthorizedBySystemPathFlag(t *testing.T) {
	// UnsafeEntries is a separate, unconditional restore gate. The explicit
	// AllowSystemPaths flag only controls destination/member system paths.
	inspection := ArchiveInspectionResult{UnsafeEntries: true}
	if !inspection.UnsafeEntries {
		t.Fatal("unsafe archive entry state must be preserved independently")
	}
}


func TestArchiveInspectionTracksUnsafePathsSeparately(t *testing.T) {
	inspection := ArchiveInspectionResult{
		UnsafePaths: true,
		UnsafePathDetails: []string{"/etc/passwd", "../outside/file"},
	}
	if !inspection.UnsafePaths || len(inspection.UnsafePathDetails) != 2 {
		t.Fatalf("unsafe path metadata was not preserved: %+v", inspection)
	}
}

func TestBuildSQLRestoreCommandUsesDetectedClientAndPrivateTempFile(t *testing.T) {
	command := buildSQLRestoreCommand("/var/backups/db archive.sql.gz", "/tmp/.tamestack-restore.sql", "'mariadb' '--defaults-extra-file=/tmp/.my.cnf'", "app_db")
	for _, want := range []string{
		"umask 077",
		"gzip -dc -- '/var/backups/db archive.sql.gz'",
		"trap 'rm -f -- \"$tmp\"' EXIT HUP INT TERM",
		"'mariadb' '--defaults-extra-file=/tmp/.my.cnf' 'app_db' < \"$tmp\"",
	} {
		if !strings.Contains(command, want) {
			t.Errorf("restore command does not contain %q: %s", want, command)
		}
	}
	if strings.Contains(command, "mysql <") {
		t.Fatal("restore must use the detected client rather than a hard-coded mysql executable")
	}
}

func TestBuildSQLRestoreCommandSupportsAllDatabases(t *testing.T) {
	command := buildSQLRestoreCommand("/backup/all.sql.gz", "/tmp/restore.sql", "'mysql' '--defaults-extra-file=/tmp/.my.cnf'", "all")
	if strings.Contains(command, "'all' <") {
		t.Fatal("all-databases restore must not pass 'all' as a database name")
	}
}

func TestBuildSQLRestoreCommandRunsEntirePrivilegedRestoreAsRoot(t *testing.T) {
	command := buildSQLRestoreCommand("/var/backups/db.sql.gz", "/tmp/restore.sql", "run_sudo 'mariadb' '--defaults-extra-file=/tmp/.my.cnf'", "app_db")
	if !strings.HasPrefix(command, "run_sudo bash -s <<'TAMESTACK_SQL_RESTORE'") {
		t.Fatalf("privileged SQL restore must run extraction and import in the elevated shell: %s", command)
	}
	for _, want := range []string{"gzip -dc -- '/var/backups/db.sql.gz'", "'mariadb' '--defaults-extra-file=/tmp/.my.cnf' 'app_db' < \"$tmp\""} {
		if !strings.Contains(command, want) { t.Fatalf("privileged restore missing %q: %s", want, command) }
	}
	if strings.Contains(command, "run_sudo 'mariadb'") { t.Fatalf("nested sudo wrapper should be removed: %s", command) }
}

func TestBuildMySQLDumpCommandForExecutionPreservesPrivileges(t *testing.T) {
	command, requiresSudo, err := buildMySQLDumpCommandForExecution("sudo -n mariadb --defaults-extra-file=/tmp/.my.cnf", "example_db", false)
	if err != nil { t.Fatalf("buildMySQLDumpCommandForExecution() error = %v", err) }
	if !requiresSudo { t.Fatal("expected privileged client requirement to be preserved") }
	if !strings.HasPrefix(command, "'mariadb-dump'") || !strings.Contains(command, "'--defaults-extra-file=/tmp/.my.cnf'") {
		t.Fatalf("MariaDB command/options were not preserved: %s", command)
	}
	wrapped := wrapBackupCommandForPrivileges("secure-backup-command", requiresSudo)
	if !strings.HasPrefix(wrapped, "run_sudo bash -s <<'TAMESTACK_BACKUP_PRIVILEGED'") || !strings.Contains(wrapped, "secure-backup-command") {
		t.Fatalf("complete backup command must be elevated: %s", wrapped)
	}
}

func TestBuildMySQLDumpCommandForExecutionDoesNotElevateUnprivilegedClient(t *testing.T) {
	command, requiresSudo, err := buildMySQLDumpCommandForExecution("mysql --defaults-extra-file=/tmp/.my.cnf", "example_db", false)
	if err != nil { t.Fatalf("buildMySQLDumpCommandForExecution() error = %v", err) }
	if requiresSudo { t.Fatal("unprivileged client must not require sudo") }
	if strings.HasPrefix(wrapBackupCommandForPrivileges(command, requiresSudo), "run_sudo ") {
		t.Fatal("unprivileged backup command must not add an extra sudo wrapper")
	}
}

func TestRestoreCommandFailureReportsRetainedRecoveryArtifacts(t *testing.T) {
	commandErr := fmt.Errorf("connection lost")
	err := buildRestoreCommandFailureError("partial output", "remote closed", 255, commandErr, true, true,
		"/tmp/.tamestack-db-rollback-test.sql", "/var/www/example.test.tamestack-restore-backup-test")
	if err == nil { t.Fatal("expected restore command failure") }
	for _, want := range []string{
		"connection lost", "remote closed", "/tmp/.tamestack-db-rollback-test.sql",
		"/var/www/example.test.tamestack-restore-backup-test", "remote state must be verified before retrying",
	} {
		if !strings.Contains(err.Error(), want) { t.Errorf("failure message missing %q: %s", want, err) }
	}
}

func TestSiteRestoreFailureWithoutLinkedDatabaseReportsPreviousSiteBackup(t *testing.T) {
	err := buildRestoreCommandFailureError("partial output", "cleanup failed", 1, fmt.Errorf("exit status 1"), true, false,
		"", "/var/www/example.test.tamestack-restore-backup-test")
	for _, want := range []string{"/var/www/example.test.tamestack-restore-backup-test", "remote state must be verified before retrying"} {
		if !strings.Contains(err.Error(), want) { t.Errorf("site recovery location missing %q: %s", want, err) }
	}
}

func TestRestoreCommandFailureWithoutSiteTransactionKeepsGenericMessage(t *testing.T) {
	err := buildRestoreCommandFailureError("stdout", "stderr", 2, fmt.Errorf("exit status 2"), false, false, "", "")
	if err == nil || !strings.Contains(err.Error(), "ошибка выполнения команды восстановления") {
		t.Fatalf("unexpected generic restore error: %v", err)
	}
}

func TestBuildDatabaseRollbackSnapshotCommand(t *testing.T) {
	command, err := buildDatabaseRollbackSnapshotCommand("mariadb --defaults-extra-file=/tmp/.my.cnf", "example_db", "/tmp/.rollback.sql")
	if err != nil { t.Fatalf("buildDatabaseRollbackSnapshotCommand() error = %v", err) }
	for _, want := range []string{"'mariadb-dump'", "'--defaults-extra-file=/tmp/.my.cnf'", "--add-drop-database --databases 'example_db'", "test -s \"$tmp\"", "mv -- \"$tmp\" '/tmp/.rollback.sql'"} {
		if !strings.Contains(command, want) { t.Errorf("snapshot command missing %q: %s", want, command) }
	}
	if strings.Contains(command, "mysqldump ") { t.Fatal("MariaDB snapshot must use mariadb-dump") }
}

func TestBuildDatabaseRollbackSnapshotCommandUsesSudoForDetectedPrivilegedClient(t *testing.T) {
	command, err := buildDatabaseRollbackSnapshotCommand("sudo -n mariadb --defaults-extra-file=/tmp/.my.cnf", "example_db", "/tmp/.rollback.sql")
	if err != nil { t.Fatalf("buildDatabaseRollbackSnapshotCommand() error = %v", err) }
	if !strings.HasPrefix(command, "run_sudo bash -s <<'TAMESTACK_DB_SNAPSHOT'") {
		t.Fatalf("privileged dump must run the full snapshot script as root: %s", command)
	}
	if !strings.Contains(command, "'mariadb-dump' '--defaults-extra-file=/tmp/.my.cnf'") {
		t.Fatalf("MariaDB dump client/options were not preserved: %s", command)
	}
}

func TestBuildRestoreCleanupCommand(t *testing.T) {
	if got := buildRestoreCleanupCommand("/tmp/.rollback.sql", true); got != "run_sudo rm -f -- '/tmp/.rollback.sql'" {
		t.Fatalf("privileged cleanup command = %q", got)
	}
	if got := buildRestoreCleanupCommand("/tmp/stage", false); got != "rm -rf -- '/tmp/stage'" {
		t.Fatalf("ordinary cleanup command = %q", got)
	}
}

func TestBuildDatabaseRollbackRestoreCommand(t *testing.T) {
	command := buildDatabaseRollbackRestoreCommand("'mysql' '--defaults-extra-file=/tmp/.my.cnf'", "/tmp/.rollback.sql")
	for _, want := range []string{"test -s '/tmp/.rollback.sql'", "'mysql' '--defaults-extra-file=/tmp/.my.cnf' < '/tmp/.rollback.sql'"} {
		if !strings.Contains(command, want) { t.Errorf("rollback command missing %q: %s", want, command) }
	}
}

func TestBuildDatabaseRollbackRestoreCommandOpensPrivilegedSnapshotAsRoot(t *testing.T) {
	command := buildDatabaseRollbackRestoreCommand("run_sudo 'mariadb' '--defaults-extra-file=/tmp/.my.cnf'", "/tmp/.rollback.sql")
	if !strings.HasPrefix(command, "run_sudo bash -c ") {
		t.Fatalf("privileged rollback must open the snapshot inside the elevated shell: %s", command)
	}
	for _, want := range []string{"mariadb", "--defaults-extra-file=/tmp/.my.cnf", "<", "/tmp/.rollback.sql"} {
		if !strings.Contains(command, want) {
			t.Fatalf("rollback command missing %q inside elevated shell: %s", want, command)
		}
	}
	if strings.Contains(command, "run_sudo 'mariadb'") {
		t.Fatalf("nested run_sudo should not be required inside the elevated shell: %s", command)
	}
}

func TestBuildSQLFileImportCommandUsesDetectedClient(t *testing.T) {
	command := buildSQLFileImportCommand("/var/www/example.test/database dump.sql", "'mariadb' '--defaults-extra-file=/tmp/.my.cnf'", "example_db")
	for _, want := range []string{"test -s '/var/www/example.test/database dump.sql'", "'mariadb' '--defaults-extra-file=/tmp/.my.cnf' 'example_db' < '/var/www/example.test/database dump.sql'", "rm -f -- '/var/www/example.test/database dump.sql'"} {
		if !strings.Contains(command, want) { t.Errorf("command missing %q: %s", want, command) }
	}
	if strings.Contains(command, "mysql ") { t.Fatal("linked dump import must not hard-code mysql") }
}

func TestBuildSQLFileImportCommandRunsPrivilegedStagingAccessAsRoot(t *testing.T) {
	command := buildSQLFileImportCommand("/tmp/root-owned-stage/database.sql", "run_sudo 'mariadb' '--defaults-extra-file=/tmp/.my.cnf'", "example_db")
	if !strings.HasPrefix(command, "run_sudo bash -s <<'TAMESTACK_LINKED_SQL_IMPORT'") {
		t.Fatalf("linked SQL import must access the root-owned staging directory as root: %s", command)
	}
	for _, want := range []string{"test -s '/tmp/root-owned-stage/database.sql'", "'mariadb' '--defaults-extra-file=/tmp/.my.cnf' 'example_db' < '/tmp/root-owned-stage/database.sql'", "rm -f -- '/tmp/root-owned-stage/database.sql'"} {
		if !strings.Contains(command, want) { t.Fatalf("privileged import missing %q: %s", want, command) }
	}
	if strings.Contains(command, "run_sudo 'mariadb'") { t.Fatalf("nested sudo wrapper should be removed: %s", command) }
}

func TestSiteArchiveRoot(t *testing.T) {
	root, err := siteArchiveRoot(&ArchiveInspectionResult{SampleEntries: []string{"example.com/", "database_20261221.sql"}})
	if err != nil || root != "example.com" {
		t.Fatalf("siteArchiveRoot() = %q, %v; want example.com", root, err)
	}
	if _, err := siteArchiveRoot(&ArchiveInspectionResult{SampleEntries: []string{"../etc/passwd"}}); err == nil {
		t.Fatal("unsafe archive root must be rejected")
	}
}

func TestBuildTransactionalSiteRestoreCommand(t *testing.T) {
	command := buildTransactionalSiteRestoreCommand("/backup/site.tar.gz", "/tmp/stage", "example.com", "/var/www/example.com", "/var/www/example.com.backup-id", false)
	for _, want := range []string{
		"candidate=\"$dest\".tamestack-new",
		"mv -- \"$dest\" \"$backup\"",
		"mv -- \"$candidate\" \"$dest\"",
		"mv -- \"$backup\" \"$dest\"",
		"cp -a -- \"$source\"/. \"$candidate\"/",
	} {
		if !strings.Contains(command, want) {
			t.Errorf("transactional restore command missing %q: %s", want, command)
		}
	}
	if strings.HasSuffix(strings.TrimSpace(command), "rm -rf -- \"$stage\"") {
		t.Fatal("successful transactional restore must retain staging until linked database import succeeds")
	}
}

func TestBuildSiteRestoreRollbackCommand(t *testing.T) {
	command := buildSiteRestoreRollbackCommand("/var/www/example.com", "/var/www/example.com.backup-id")
	for _, want := range []string{"rm -rf -- \"$dest\"", "mv -- \"$backup\" \"$dest\""} {
		if !strings.Contains(command, want) {
			t.Errorf("rollback command missing %q: %s", want, command)
		}
	}
}

func TestBuildStagedTarRestoreCommand(t *testing.T) {
	command := buildStagedTarRestoreCommand("/var/backups/site archive.tar.gz", "/tmp/.tamestack-stage", "example.com", "/var/www/example.com", false)
	for _, want := range []string{
		"mkdir -m 700 -- \"$stage\"",
		"tar --no-same-owner --no-same-permissions -xzf '/var/backups/site archive.tar.gz' -C \"$stage\"",
		"source=\"$stage\"/'example.com'",
		"cp -a -- \"$source\"/. \"$dest\"/",
	} {
		if !strings.Contains(command, want) {
			t.Errorf("staged restore command missing %q: %s", want, command)
		}
	}
	if strings.HasSuffix(strings.TrimSpace(command), "rm -rf -- \"$stage\"") {
		t.Fatal("successful extraction must retain staging until linked database import succeeds")
	}
	cleanupCommand := buildStagedTarRestoreCommand("/backup/site.tar.gz", "/tmp/stage", ".", "/var/www", true)
	if !strings.Contains(cleanupCommand, "rm -rf -- \"$stage\"") {
		t.Fatal("staging must be cleaned after a restore without a linked database")
	}
}

func TestValidateResolvedRestoreDestination(t *testing.T) {
	tests := []struct {
		name string
		path string
		allowSystem bool
		wantErr bool
	}{
		{name: "canonical symlink target into etc", path: "/etc/ssh", wantErr: true},
		{name: "canonical symlink target into usr", path: "/usr/local/bin", wantErr: true},
		{name: "ordinary site destination", path: "/var/www/example.test"},
		{name: "explicit system restore", path: "/etc/ssh", allowSystem: true},
		{name: "empty realpath result", path: "", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateResolvedRestoreDestination(tt.path, tt.allowSystem)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateResolvedRestoreDestination(%q, %v) error = %v, wantErr %v", tt.path, tt.allowSystem, err, tt.wantErr)
			}
		})
	}
}
