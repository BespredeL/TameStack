package backup

import (
	"context"
	"fmt"
	"path"
	"strings"

	"tamestack/internal/db"
	databaseModule "tamestack/internal/modules/database"
	"tamestack/internal/ssh"
)

// buildSQLRestoreCommand restores a compressed SQL dump using the already
// detected MySQL client and its authentication options. The temporary plaintext
// dump is private and removed on every exit path.
func buildSQLRestoreCommand(archivePath, temporaryPath, mysqlCommand, databaseName string) string {
	databaseArg := ""
	if databaseName != "" && databaseName != "all" {
		databaseArg = " " + ssh.ShellEscape(databaseName)
	}
	privileged := strings.HasPrefix(mysqlCommand, "run_sudo ")
	mysqlCommand = strings.TrimPrefix(mysqlCommand, "run_sudo ")
	script := fmt.Sprintf("set -eu; umask 077; tmp=%s; trap 'rm -f -- \"$tmp\"' EXIT HUP INT TERM; gzip -dc -- %s > \"$tmp\"; test -s \"$tmp\"; %s%s < \"$tmp\"",
		ssh.ShellEscape(temporaryPath),
		ssh.ShellEscape(archivePath),
		mysqlCommand,
		databaseArg,
	)
	if privileged {
		return "run_sudo bash -s <<'TAMESTACK_SQL_RESTORE'\n" + script + "\nTAMESTACK_SQL_RESTORE"
	}
	return script
}

func resolveRestoreDestination(ctx context.Context, client *ssh.SSHClient, destination string, allowSystemPaths bool) (string, error) {
	if err := ssh.ValidateRemotePath(destination, false); err != nil {
		return "", err
	}
	out, stderr, code, err := client.NewCommand(fmt.Sprintf("realpath -m -- %s", ssh.ShellEscape(destination))).WithSudo().Exec(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to resolve restore destination %s: %s: %w", destination, strings.TrimSpace(string(stderr)), err)
	}
	if code != 0 {
		return "", fmt.Errorf("failed to resolve restore destination %s (exit %d): %s", destination, code, strings.TrimSpace(string(stderr)))
	}
	resolved := strings.TrimSpace(string(out))
	if resolved == "" {
		return "", fmt.Errorf("remote realpath returned an empty restore destination")
	}
	if err := validateResolvedRestoreDestination(resolved, allowSystemPaths); err != nil {
		return "", err
	}
	return resolved, nil
}

func validateResolvedRestoreDestination(resolved string, allowSystemPaths bool) error {
	if strings.TrimSpace(resolved) == "" {
		return fmt.Errorf("remote realpath returned an empty restore destination")
	}
	if err := ValidateRestoreDestination(resolved, allowSystemPaths); err != nil {
		return fmt.Errorf("resolved restore destination is not allowed: %w", err)
	}
	return nil
}

func siteArchiveRoot(inspection *ArchiveInspectionResult) (string, error) {
	if inspection == nil || len(inspection.SampleEntries) == 0 {
		return "", fmt.Errorf("site archive does not contain a usable root directory")
	}
	first := strings.TrimPrefix(inspection.SampleEntries[0], "./")
	root := strings.Split(path.Clean(first), "/")[0]
	if root == "" || root == "." || root == ".." || strings.HasPrefix(root, "/") {
		return "", fmt.Errorf("site archive has an invalid top-level root %q", first)
	}
	if err := ssh.ValidateToken(root, "site archive root"); err != nil {
		return "", err
	}
	return root, nil
}

func buildRestoreCommandFailureError(stdout, stderr string, code int, commandErr error, siteTransaction, linkedDatabase bool, snapshotPath, siteBackupPath string) error {
	if !siteTransaction {
		return fmt.Errorf("ошибка выполнения команды восстановления: %s %s %v", stdout, stderr, commandErr)
	}
	if linkedDatabase {
		return fmt.Errorf("site restore command failed before linked database import (exit %d): %s %s %v; database rollback snapshot retained at %s; previous site backup, if created, is at %s; remote state must be verified before retrying",
			code, strings.TrimSpace(stdout), strings.TrimSpace(stderr), commandErr, snapshotPath, siteBackupPath)
	}
	return fmt.Errorf("site restore command failed (exit %d): %s %s %v; previous site backup, if created, is at %s; remote state must be verified before retrying",
		code, strings.TrimSpace(stdout), strings.TrimSpace(stderr), commandErr, siteBackupPath)
}

func buildTransactionalSiteRestoreCommand(archivePath, stagingDir, archiveRoot, destination, backupDir string, cleanupStage bool) string {
	stage := ssh.ShellEscape(stagingDir)
	dest := ssh.ShellEscape(destination)
	backup := ssh.ShellEscape(backupDir)
	root := ssh.ShellEscape(archiveRoot)
	cleanup := ""
	if cleanupStage {
		cleanup = "rm -rf -- \"$stage\""
	}
	return fmt.Sprintf(`set -eu
umask 022
stage=%s
dest=%s
backup=%s
parent=$(dirname -- "$dest")
candidate="$dest".tamestack-new
mkdir -m 700 -- "$stage"
if ! tar --no-same-owner --no-same-permissions -xzf %s -C "$stage"; then
    rm -rf -- "$stage"
    exit 1
fi
if [ %s = "." ]; then
    source="$stage"
else
    source="$stage"/%s
    test -d "$source"
fi
mkdir -p -- "$parent"
mkdir -m 700 -- "$candidate"
if ! cp -a -- "$source"/. "$candidate"/; then
    rm -rf -- "$candidate" "$stage"
    exit 1
fi
if [ -e "$dest" ] || [ -L "$dest" ]; then
    mv -- "$dest" "$backup"
fi
if ! mv -- "$candidate" "$dest"; then
    if [ -e "$backup" ] || [ -L "$backup" ]; then
        mv -- "$backup" "$dest"
    fi
    rm -rf -- "$candidate" "$stage"
    exit 1
fi
%s
`, stage, dest, backup, ssh.ShellEscape(archivePath), root, root, cleanup)
}

func buildSiteRestoreRollbackCommand(destination, backupDir string) string {
	return fmt.Sprintf(`set -eu
dest=%s
backup=%s
if [ -e "$backup" ] || [ -L "$backup" ]; then
    rm -rf -- "$dest"
    mv -- "$backup" "$dest"
else
    rm -rf -- "$dest"
fi
`, ssh.ShellEscape(destination), ssh.ShellEscape(backupDir))
}

func buildStagedTarRestoreCommand(archivePath, stagingDir, archiveRoot, destination string, cleanupStage bool) string {
	stage := ssh.ShellEscape(stagingDir)
	dest := ssh.ShellEscape(destination)
	root := ssh.ShellEscape(archiveRoot)
	cleanup := ""
	if cleanupStage {
		cleanup = "rm -rf -- \"$stage\""
	}
	return fmt.Sprintf(`set -eu
umask 022
stage=%s
dest=%s
mkdir -m 700 -- "$stage"
if ! tar --no-same-owner --no-same-permissions -xzf %s -C "$stage"; then
    rm -rf -- "$stage"
    exit 1
fi
if [ %s = "." ]; then
    source="$stage"
else
    source="$stage"/%s
    test -d "$source"
fi
mkdir -p -- "$dest"
cp -a -- "$source"/. "$dest"/
%s
`, stage, dest, ssh.ShellEscape(archivePath), root, root, cleanup)
}

func buildMySQLDumpCommandForExecution(mysqlCommand, databaseName string, allDatabases bool) (string, bool, error) {
	return databaseModule.BuildMySQLDumpCommand(mysqlCommand, databaseName, allDatabases)
}

func wrapBackupCommandForPrivileges(command string, privileged bool) string {
	if !privileged {
		return command
	}
	return "run_sudo bash -s <<'TAMESTACK_BACKUP_PRIVILEGED'\n" + command + "\nTAMESTACK_BACKUP_PRIVILEGED"
}

func buildRestoreCleanupCommand(remotePath string, privileged bool) string {
	command := "rm -rf -- " + ssh.ShellEscape(remotePath)
	if privileged {
		return "run_sudo rm -f -- " + ssh.ShellEscape(remotePath)
	}
	return command
}

func buildDatabaseRollbackSnapshotCommand(mysqlCommand, databaseName, snapshotPath string) (string, error) {
	if err := ssh.ValidateRemotePath(snapshotPath, false); err != nil {
		return "", err
	}
	dumpCommand, requiresSudo, err := databaseModule.BuildMySQLDumpCommand(mysqlCommand, databaseName, false)
	if err != nil {
		return "", err
	}
	databaseArg := ssh.ShellEscape(databaseName)
	if !strings.HasSuffix(dumpCommand, databaseArg) {
		return "", fmt.Errorf("generated database dump command does not end with the validated database name")
	}
	// --databases together with --add-drop-database makes rollback recreate the
	// schema, removing tables that were introduced by a partially applied import.
	dumpCommand = strings.TrimSuffix(dumpCommand, databaseArg) + "--add-drop-database --databases " + databaseArg
	tmpPath := snapshotPath + ".partial"
	script := fmt.Sprintf(`set -eu
umask 077
tmp=%s
trap 'rm -f -- "$tmp"' EXIT HUP INT TERM
%s > "$tmp"
test -s "$tmp"
mv -- "$tmp" %s
trap - EXIT HUP INT TERM
`, ssh.ShellEscape(tmpPath), dumpCommand, ssh.ShellEscape(snapshotPath))
	if requiresSudo {
		return "run_sudo bash -s <<'TAMESTACK_DB_SNAPSHOT'\n" + script + "\nTAMESTACK_DB_SNAPSHOT", nil
	}
	return script, nil
}

func buildDatabaseRollbackRestoreCommand(mysqlCommand, snapshotPath string) string {
	innerCommand := fmt.Sprintf("set -eu; test -s %s; %s < %s",
		ssh.ShellEscape(snapshotPath), strings.TrimPrefix(mysqlCommand, "run_sudo "), ssh.ShellEscape(snapshotPath))
	if strings.HasPrefix(mysqlCommand, "run_sudo ") {
		// The snapshot is created with umask 077 by the privileged dump process.
		// Keep the redirection inside the elevated shell so the SSH user does not
		// need read access to the root-owned recovery artifact.
		return "run_sudo bash -c " + ssh.ShellEscape(innerCommand)
	}
	return innerCommand
}

func buildSQLFileImportCommand(sqlPath, mysqlCommand, databaseName string) string {
	privileged := strings.HasPrefix(mysqlCommand, "run_sudo ")
	mysqlCommand = strings.TrimPrefix(mysqlCommand, "run_sudo ")
	script := fmt.Sprintf("set -eu; test -s %s; %s %s < %s; rm -f -- %s",
		ssh.ShellEscape(sqlPath), mysqlCommand, ssh.ShellEscape(databaseName),
		ssh.ShellEscape(sqlPath), ssh.ShellEscape(sqlPath))
	if privileged {
		return "run_sudo bash -s <<'TAMESTACK_LINKED_SQL_IMPORT'\n" + script + "\nTAMESTACK_LINKED_SQL_IMPORT"
	}
	return script
}

func buildBackupArchivePresenceCommand(remotePath string) (string, error) {
	if err := ssh.ValidateRemotePath(remotePath, false); err != nil {
		return "", err
	}
	escaped := ssh.ShellEscape(remotePath)
	return fmt.Sprintf("if [ -f %s ] && [ ! -L %s ] && [ -s %s ]; then printf present; else printf missing; fi", escaped, escaped, escaped), nil
}

func backupBelongsToRetentionServer(record *db.BackupRecord, serverID string) bool {
	return record != nil && (record.ServerID == "" || record.ServerID == serverID)
}

// validateBackupTarget validates values that become part of a remote archive filename or DB argument.
func validateBackupTarget(backupType, targetName string) error {
	switch backupType {
	case "site":
		if targetName == "all" || targetName == "." {
			return nil
		}
		return ssh.ValidateToken(targetName, "site backup target")
	case "database":
		if targetName == "" || targetName == "all" {
			return nil
		}
		return ssh.ValidateIdent(targetName, "database backup target")
	case "config", "full":
		return nil
	default:
		return fmt.Errorf("unsupported backup type: %s", backupType)
	}
}

// secureBackupCommand prevents backup name collisions, creates private files and removes
// incomplete archives on command failure. The lock directory is acquired atomically.
func secureBackupCommand(command, archivePath string) string {
	archive := ssh.ShellEscape(archivePath)
	lock := ssh.ShellEscape(archivePath + ".lock")
	return fmt.Sprintf(`(
set -eu
umask 077
ARCHIVE=%s
LOCK_DIR=%s
if ! mkdir -- "$LOCK_DIR"; then
    echo "backup archive is already being created" >&2
    exit 1
fi
REMOVE_ARCHIVE=0
cleanup() {
    rc=$?
    trap - EXIT
    if [ "$REMOVE_ARCHIVE" = "1" ] && [ "$rc" -ne 0 ]; then
        rm -f -- "$ARCHIVE"
    fi
    rmdir -- "$LOCK_DIR" 2>/dev/null || true
    exit "$rc"
}
trap cleanup EXIT
if [ -e "$ARCHIVE" ]; then
    echo "backup archive already exists; refusing to overwrite it" >&2
    exit 1
fi
REMOVE_ARCHIVE=1
(
%s
)
)`, archive, lock, command)
}

// backupArchivePermissionsCommand keeps archives private: they can contain database dumps,
// environment files, private keys, and application configuration.
func backupArchivePermissionsCommand(archivePath string) string {
	return "chmod 600 " + ssh.ShellEscape(archivePath)
}
