package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"
	"time"

	"tamestack/internal/config"
	"tamestack/internal/crypto"
	"tamestack/internal/db"
	databaseModule "tamestack/internal/modules/database"
	"tamestack/internal/module"
	"tamestack/internal/ssh"
	"tamestack/internal/tasks"

	"github.com/google/uuid"
)

type Service struct {
	module.Base
	engine *tasks.Engine
}

func NewService(cfg *config.AppConfig, database *db.DB, vault *crypto.Vault, pool *ssh.Pool, engine *tasks.Engine) *Service {
	s := &Service{
		Base:   module.Base{Cfg: cfg, Database: database, Vault: vault, Pool: pool},
		engine: engine,
	}

	engine.RegisterHandler("backup_create", s.handleBackupCreateTask)
	engine.RegisterHandler("backup_restore", s.handleBackupRestoreTask)
	engine.RegisterHandler("backup_delete", s.handleDeleteBackupTask)

	return s
}

func (s *Service) execCmd(ctx context.Context, client *ssh.SSHClient, cmd string) (string, string, int, error) {
	stdout, stderr, code, err := client.NewCommand(cmd).WithSudo().Exec(ctx)
	return string(stdout), string(stderr), code, err
}

func parseFreeDiskKB(output string) (int64, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) < 2 {
		return 0, fmt.Errorf("unexpected df output: missing data row")
	}
	fields := strings.Fields(lines[len(lines)-1])
	if len(fields) < 4 {
		return 0, fmt.Errorf("unexpected df output: expected at least 4 columns")
	}
	freeKB, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid available disk space %q: %w", fields[3], err)
	}
	if freeKB < 0 {
		return 0, fmt.Errorf("invalid negative available disk space: %d KB", freeKB)
	}
	return freeKB, nil
}

// ListBackups returns all created archives for a server.
func (s *Service) ListBackups(ctx context.Context, serverID string) ([]*db.BackupRecord, error) {
	return s.Database.ListBackups(ctx, serverID)
}

// InspectArchive performs preflight inspection of an archive.
func (s *Service) InspectArchive(ctx context.Context, serverID, filePath string) (*ArchiveInspectionResult, error) {
	client, _, err := s.GetSSHClient(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return InspectArchive(ctx, client, filePath)
}

// DownloadBackup downloads a remote archive over SFTP to a local path.
func (s *Service) DownloadBackup(ctx context.Context, serverID, backupID, localDestPath string, progress DownloadProgressReporter) (string, error) {
	backupRec, err := s.Database.GetBackup(ctx, backupID)
	if err != nil {
		return "", fmt.Errorf("backup record not found: %w", err)
	}
	if backupRec == nil {
		return "", fmt.Errorf("backup record %s does not exist", backupID)
	}
	if backupRec.ServerID != "" && backupRec.ServerID != serverID {
		return "", fmt.Errorf("backup %s belongs to server %s, not %s", backupID, backupRec.ServerID, serverID)
	}
	if err := ssh.ValidateRemotePath(backupRec.FilePath, false); err != nil {
		return "", fmt.Errorf("backup record contains an invalid remote path: %w", err)
	}

	client, _, err := s.GetSSHClient(ctx, serverID)
	if err != nil {
		return "", err
	}

	checksum, err := DownloadArchiveFromRemote(ctx, client, backupRec.FilePath, localDestPath, progress)
	if err != nil {
		return "", err
	}

	// Persist each state transition. The file is already downloaded, so report
	// a persistence failure explicitly rather than claiming the operation is
	// fully recorded in the database.
	if err := s.Database.MarkBackupOffsite(ctx, backupID, time.Now()); err != nil {
		return checksum, fmt.Errorf("backup was downloaded and verified, but offsite status could not be saved: %w", err)
	}
	if err := s.Database.MarkBackupVerified(ctx, backupID, true, checksum); err != nil {
		return checksum, fmt.Errorf("backup was downloaded, but verification status could not be saved: %w", err)
	}

	return checksum, nil
}

// VerifyBackup checks remote archive integrity and updates verified status in database.
func (s *Service) VerifyBackup(ctx context.Context, serverID, backupID string) (bool, error) {
	backupRec, err := s.Database.GetBackup(ctx, backupID)
	if err != nil {
		return false, fmt.Errorf("backup record not found: %w", err)
	}
	if backupRec == nil {
		return false, fmt.Errorf("backup record %s does not exist", backupID)
	}
	if backupRec.ServerID != "" && backupRec.ServerID != serverID {
		return false, fmt.Errorf("backup %s belongs to server %s, not %s", backupID, backupRec.ServerID, serverID)
	}
	if err := ssh.ValidateRemotePath(backupRec.FilePath, false); err != nil {
		return false, fmt.Errorf("backup record contains an invalid remote path: %w", err)
	}

	client, _, err := s.GetSSHClient(ctx, serverID)
	if err != nil {
		return false, err
	}

	if err := CheckArchiveIntegrity(ctx, client, backupRec.FilePath); err != nil {
		return false, err
	}

	if err := s.Database.MarkBackupVerified(ctx, backupID, true, ""); err != nil {
		return false, fmt.Errorf("archive integrity passed, but verification status could not be saved: %w", err)
	}
	return true, nil
}

// CreateBackup enqueues a backup task.
func (s *Service) CreateBackup(ctx context.Context, req CreateBackupRequest) (*db.TaskRecord, error) {
	if req.TargetPath == "" {
		req.TargetPath = "/var/backups/TameStack"
	}
	if req.RetentionDays <= 0 {
		req.RetentionDays = 14
	}

	payload, _ := json.Marshal(req)
	return s.engine.Submit(
		req.ServerID,
		"backup_create",
		fmt.Sprintf("Создание бэкапа (%s: %s)", req.BackupType, req.TargetName),
		string(payload),
	)
}

// RestoreBackup enqueues an archive restore task.
func (s *Service) RestoreBackup(ctx context.Context, req RestoreBackupRequest) (*db.TaskRecord, error) {
	payload, _ := json.Marshal(req)
	return s.engine.Submit(
		req.ServerID,
		"backup_restore",
		fmt.Sprintf("Восстановление из архива: %s", path.Base(req.FilePath)),
		string(payload),
	)
}

// DeleteBackup removes archive from disk and database.
func (s *Service) DeleteBackup(ctx context.Context, serverID string, backupID string) error {
	target, err := s.Database.GetBackup(ctx, backupID)
	if err != nil {
		return err
	}

	if target != nil && target.ServerID != "" && target.ServerID != serverID {
		return fmt.Errorf("backup %s belongs to server %s, not %s", backupID, target.ServerID, serverID)
	}

	if target != nil && target.FilePath != "" {
		if err := ssh.ValidateRemotePath(target.FilePath, false); err != nil {
			return fmt.Errorf("refusing to delete backup with invalid remote path: %w", err)
		}
		client, _, err := s.GetSSHClient(ctx, serverID)
		if err != nil {
			return fmt.Errorf("cannot delete backup record while remote archive removal is unconfirmed: %w", err)
		}
		_, stderr, code, execErr := s.execCmd(ctx, client, fmt.Sprintf("rm -f -- %s && test ! -e %s", ssh.ShellEscape(target.FilePath), ssh.ShellEscape(target.FilePath)))
		if execErr != nil {
			return fmt.Errorf("failed to remove remote backup archive; database record was preserved: %s: %w", strings.TrimSpace(stderr), execErr)
		}
		if code != 0 {
			return fmt.Errorf("failed to remove remote backup archive (exit %d); database record was preserved: %s", code, strings.TrimSpace(stderr))
		}
	}

	return s.Database.DeleteBackup(ctx, backupID)
}

func parseHomeDir(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if strings.HasPrefix(line, "/") {
			return line
		}
	}
	return ""
}


// --- Task Handlers ---

func (s *Service) handleBackupCreateTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	if task.ServerID == "" {
		return "", fmt.Errorf("task has no associated server")
	}
	client, serverRecord, err := s.GetSSHClient(ctx, task.ServerID)
	if err != nil {
		return "", err
	}

	var req CreateBackupRequest
	if err := json.Unmarshal([]byte(task.Payload), &req); err != nil {
		return "", fmt.Errorf("invalid payload: %w", err)
	}

	if strings.HasPrefix(req.TargetPath, "~") {
		if req.TargetPath != "~" && !strings.HasPrefix(req.TargetPath, "~/") {
			return "", fmt.Errorf("unsupported home-relative backup path %q", req.TargetPath)
		}
		outHome, homeStderr, homeCode, homeErr := client.NewCommand("printf '%s' \"$HOME\"").Exec(ctx)
		if homeErr != nil {
			return "", fmt.Errorf("failed to resolve remote home directory: %s: %w", strings.TrimSpace(string(homeStderr)), homeErr)
		}
		if homeCode != 0 {
			return "", fmt.Errorf("failed to resolve remote home directory (exit %d): %s", homeCode, strings.TrimSpace(string(homeStderr)))
		}
		homeDir := strings.TrimSpace(string(outHome))
		if err := ssh.ValidateRemotePath(homeDir, false); err != nil {
			return "", fmt.Errorf("remote home directory is not a safe absolute path: %w", err)
		}
		req.TargetPath = path.Clean(homeDir + strings.TrimPrefix(req.TargetPath, "~"))
	}
	if err := ssh.ValidateRemotePath(req.TargetPath, false); err != nil {
		return "", err
	}
	if req.TargetName != "" {
		if err := ssh.ValidateToken(req.TargetName, "backup target"); err != nil {
			return "", err
		}
	}
	if req.DatabaseName != "" {
		if err := ssh.ValidateIdent(req.DatabaseName, "database name"); err != nil {
			return "", err
		}
	}
	if err := validateBackupTarget(req.BackupType, req.TargetName); err != nil {
		return "", err
	}

	var mysqlCommand string
	var mysqlDefaultsFile string
	mysqlDetected := false
	mysqlRequiresSudo := false
	buildDumpCommand := func(databaseName string, allDatabases bool) (string, error) {
		if !mysqlDetected {
			serverPassword := ""
			if serverRecord != nil && serverRecord.EncryptedSecret != "" {
				if s.Vault == nil {
					return "", fmt.Errorf("cannot decrypt server credentials for MySQL backup: vault is unavailable")
				}
				serverPassword, err = s.Vault.Decrypt(serverRecord.EncryptedSecret)
				if err != nil {
					return "", fmt.Errorf("cannot decrypt server credentials for MySQL backup: %w", err)
				}
			}
			mysqlCommand, mysqlDefaultsFile, err = databaseModule.DetectMySQLClientCmd(ctx, client, serverPassword)
			if err != nil {
				return "", err
			}
			mysqlDetected = true
		}
		command, requiresSudo, err := buildMySQLDumpCommandForExecution(mysqlCommand, databaseName, allDatabases)
		if err != nil {
			return "", err
		}
		mysqlRequiresSudo = mysqlRequiresSudo || requiresSudo
		return command, nil
	}
	defer func() {
		if cleanupErr := databaseModule.CleanupMySQLDefaultsFile(ctx, client, mysqlDefaultsFile); cleanupErr != nil {
			logger.Warn(fmt.Sprintf("Не удалось удалить временный файл учётных данных MySQL: %v", cleanupErr))
		}
	}()

	logger.Info(fmt.Sprintf("Подготовка бэкапа %s для '%s'...", req.BackupType, req.TargetName))
	logger.SetStep("preparing_directories", 10)

	dest := ssh.ShellEscape(req.TargetPath)
	if _, stderr, code, err := s.execCmd(ctx, client, fmt.Sprintf("mkdir -p %s && chmod 755 %s", dest, dest)); err != nil || code != 0 {
		logger.Warn(fmt.Sprintf("Не удалось создать целевой каталог %s (%s). Пробуем создать резервный каталог в домашней директории...", req.TargetPath, strings.TrimSpace(stderr)))
		outHome, homeStderr, homeCode, homeErr := client.NewCommand("printf '%s' \"$HOME\"").Exec(ctx)
		homeDir := ""
		if homeErr == nil && homeCode == 0 {
			homeDir = parseHomeDir(string(outHome))
		}
		if homeDir == "" {
			outPwd, pwdStderr, pwdCode, pwdErr := client.NewCommand("pwd").Exec(ctx)
			if pwdErr == nil && pwdCode == 0 {
				homeDir = parseHomeDir(string(outPwd))
			} else {
				return "", fmt.Errorf("failed to resolve fallback backup directory (HOME: %s %v; pwd: %s %v, exit %d)", strings.TrimSpace(string(homeStderr)), homeErr, strings.TrimSpace(string(pwdStderr)), pwdErr, pwdCode)
			}
		}
		if err := ssh.ValidateRemotePath(homeDir, false); err != nil {
			return "", fmt.Errorf("fallback backup base directory is not a safe absolute path: %w", err)
		}
		if homeDir != "" {
			fallbackPath := path.Join(homeDir, ".TameStack", "backups")
			fallbackDest := ssh.ShellEscape(fallbackPath)
			_, fallbackStderr, fallbackCode, fallbackErr := client.NewCommand(fmt.Sprintf("mkdir -p %s && chmod 755 %s", fallbackDest, fallbackDest)).Exec(ctx)
			if fallbackErr == nil && fallbackCode == 0 {
				req.TargetPath = fallbackPath
				dest = fallbackDest
				logger.Info(fmt.Sprintf("Каталог бэкапов переключен на: %s", req.TargetPath))
			} else {
				return "", fmt.Errorf("failed to prepare backup directory: %s (fallback also failed: %s %v, exit %d)", stderr, strings.TrimSpace(string(fallbackStderr)), fallbackErr, fallbackCode)
			}
		} else {
			return "", fmt.Errorf("failed to prepare backup directory: %s %v", stderr, err)
		}
	}

	// Check free disk space before archive creation.
	logger.SetStep("checking_disk_space", 15)
	outDF, dfStderr, dfCode, dfErr := s.execCmd(ctx, client, fmt.Sprintf("df -Pk -- %s", dest))
	if dfErr != nil {
		return "", fmt.Errorf("failed to check free disk space for %s (exit %d): %s: %w", req.TargetPath, dfCode, strings.TrimSpace(dfStderr), dfErr)
	}
	if dfCode != 0 {
		return "", fmt.Errorf("failed to check free disk space for %s (exit %d): %s", req.TargetPath, dfCode, strings.TrimSpace(dfStderr))
	}
	freeKB, err := parseFreeDiskKB(outDF)
	if err != nil {
		return "", fmt.Errorf("failed to parse free disk space for %s: %w", req.TargetPath, err)
	}
	if freeKB > 0 && freeKB < 100*1024 { // Less than 100MB
		return "", fmt.Errorf("недостаточно свободного места на целевом разделе для бэкапа: свободно %d МБ, требуется минимум 100 МБ", freeKB/1024)
	}

	timestamp := time.Now().Format("20060102_150405")
	var archiveFile string
	var cmd string

	switch req.BackupType {
	case "site":
		archiveFile = fmt.Sprintf("%s/site_%s_%s.tar.gz", req.TargetPath, req.TargetName, timestamp)
		logger.SetStep("archiving_website_files", 30)

		if req.TargetName == "all" || req.TargetName == "." {
			cmd = fmt.Sprintf("tar -czf %s -C /var/www .", ssh.ShellEscape(archiveFile))
			break
		}

		// Candidate site directories, most trusted first: DocumentRoot recorded
		// in the app DB, then the /var/www/<domain> convention, then TargetName
		// as a full path (previous behavior).
		candidates := []string{"/var/www/" + req.TargetName, req.TargetName}
		sites, sErr := s.Database.ListSites(ctx, task.ServerID)
		if sErr != nil {
			return "", fmt.Errorf("failed to load site document roots for backup: %w", sErr)
		}
		for _, st := range sites {
			if st != nil && st.Domain == req.TargetName && st.DocumentRoot != "" {
				candidates = append([]string{st.DocumentRoot}, candidates...)
				break
			}
		}
		quoted := make([]string, 0, len(candidates))
		for _, c := range candidates {
			quoted = append(quoted, ssh.ShellEscape(c))
		}
		// TargetName is ValidateToken'd above, so it is safe inside the message.
		findDir := "dir=\"\"; for c in " + strings.Join(quoted, " ") + "; do " +
			"if [ -d \"$c\" ]; then dir=\"$c\"; break; fi; done; " +
			"if [ -z \"$dir\" ]; then echo \"Site directory for '" + req.TargetName + "' not found (checked DocumentRoot and /var/www)\" >&2; exit 1; fi; " +
			"dirBase=$(basename \"$dir\"); dirParent=$(dirname \"$dir\"); "

		// Check if we should dump a single site database.
		dbDumpName := req.DatabaseName
		if dbDumpName == "" && req.IncludeDatabase {
			cleanTarget := strings.ReplaceAll(req.TargetName, ".", "_")
			cleanTarget = strings.ReplaceAll(cleanTarget, "-", "_")
			dbDumpName = cleanTarget
		}

		if dbDumpName != "" {
			dumpCommand, dumpErr := buildDumpCommand(dbDumpName, false)
			if dumpErr != nil {
				return "", fmt.Errorf("failed to prepare site database dump: %w", dumpErr)
			}
			dumpBase := "database_" + timestamp + ".sql"
			cmd = fmt.Sprintf(`set -eu
dumpDir=$(mktemp -d /tmp/tamestack-site-backup.XXXXXX)
cleanup() { rm -rf -- "$dumpDir"; }
trap cleanup EXIT
dumpFile="$dumpDir/%s"
%s > "$dumpFile"
test -s "$dumpFile"
`, dumpBase, dumpCommand)
			cmd = cmd + findDir +
				fmt.Sprintf("tar -czf %s -C \"$dirParent\" \"$dirBase\" -C \"$dumpDir\" %s",
					ssh.ShellEscape(archiveFile), ssh.ShellEscape(dumpBase))
			logger.Info(fmt.Sprintf("В архив включены файлы сайта и отдельный дамп базы данных '%s'.", dbDumpName))
		} else {
			cmd = findDir + fmt.Sprintf("tar -czf %s -C \"$dirParent\" \"$dirBase\"", ssh.ShellEscape(archiveFile))
		}

	case "database":
		archiveFile = fmt.Sprintf("%s/db_%s_%s.sql.gz", req.TargetPath, req.TargetName, timestamp)
		logger.SetStep("dumping_database", 30)
		allDatabases := req.TargetName == "all" || req.TargetName == ""
		dumpCommand, dumpErr := buildDumpCommand(req.TargetName, allDatabases)
		if dumpErr != nil {
			return "", fmt.Errorf("failed to prepare database dump: %w", dumpErr)
		}
		tmpTemplate := path.Join(req.TargetPath, ".tamestack-db-dump.XXXXXX")
		cmd = fmt.Sprintf(`set -eu
TMP_SQL=$(mktemp %s)
ARCHIVE=%s
cleanup_sql() { rm -f -- "$TMP_SQL"; }
trap cleanup_sql EXIT
%s > "$TMP_SQL"
test -s "$TMP_SQL"
gzip -c "$TMP_SQL" > "$ARCHIVE"
`, ssh.ShellEscape(tmpTemplate), ssh.ShellEscape(archiveFile), dumpCommand)

	case "config":
		archiveFile = fmt.Sprintf("%s/configs_%s.tar.gz", req.TargetPath, timestamp)
		logger.SetStep("archiving_system_configs", 30)
		cmd = fmt.Sprintf(`TARGETS=""
for p in /etc/nginx /etc/apache2 /etc/httpd /etc/php /etc/mysql /etc/redis /etc/memcached; do
    if [ -e "$p" ]; then
        TARGETS="$TARGETS $p"
    fi
done
if [ -z "$TARGETS" ]; then
    echo "No standard configuration directories found to back up" >&2
    exit 1
fi
tar -czf %s $TARGETS`, ssh.ShellEscape(archiveFile))

	case "full":
		archiveFile = fmt.Sprintf("%s/full_backup_%s.tar.gz", req.TargetPath, timestamp)
		logger.SetStep("generating_full_backup", 30)
		dumpCommand, dumpErr := buildDumpCommand("", true)
		if dumpErr != nil {
			return "", fmt.Errorf("failed to prepare full database dump: %w", dumpErr)
		}
		cmd = fmt.Sprintf(`set -eu
ARCHIVE_FILE=%s
TARGET_DIR=%s
DUMP_FILE=$(mktemp "$TARGET_DIR/.tamestack-full-dump.XXXXXX")
cleanup() { rm -f -- "$DUMP_FILE"; }
trap cleanup EXIT
%s > "$DUMP_FILE"
test -s "$DUMP_FILE"
DIRS=""
for d in var/www etc/nginx etc/apache2 etc/httpd etc/php etc/mysql; do
    if [ -e "/$d" ]; then
        DIRS="$DIRS $d"
    fi
done
if [ -z "$DIRS" ]; then
    echo "No data or configuration directories found for full backup" >&2
    exit 1
fi
dumpBase=$(basename "$DUMP_FILE")
tar -czf "$ARCHIVE_FILE" -C / $DIRS -C "$TARGET_DIR" "$dumpBase"
`, ssh.ShellEscape(archiveFile), ssh.ShellEscape(req.TargetPath), dumpCommand)

	default:
		return "", fmt.Errorf("unsupported backup type: %s", req.BackupType)
	}

	cmd = secureBackupCommand(cmd, archiveFile)
	cmd = wrapBackupCommandForPrivileges(cmd, mysqlRequiresSudo)

	logger.Info(fmt.Sprintf("Выполнение команды создания бэкапа: %s", cmd))
	_, stderr, code, err := s.execCmd(ctx, client, cmd)
	if err != nil || code != 0 {
		logger.Error(fmt.Sprintf("Backup failed: %s %v", stderr, err))
		return "", fmt.Errorf("backup failed: %s", stderr)
	}

	// Any failure after archive publication must either remove the unregistered
	// artifact or explicitly report that cleanup could not be confirmed.
	cleanupCreatedArchive := func(cause error) error {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, cleanupStderr, cleanupCode, cleanupErr := s.execCmd(cleanupCtx, client,
			fmt.Sprintf("rm -f -- %s && test ! -e %s", ssh.ShellEscape(archiveFile), ssh.ShellEscape(archiveFile)))
		if cleanupErr != nil || cleanupCode != 0 {
			return fmt.Errorf("%w; cleanup of unregistered archive %s could not be confirmed (exit %d): %s %v",
				cause, archiveFile, cleanupCode, strings.TrimSpace(cleanupStderr), cleanupErr)
		}
		return cause
	}

	// Verify that the archive exists and is non-empty before marking it completed.
	sizeOut, sizeStderr, sizeCode, sizeErr := s.execCmd(ctx, client, fmt.Sprintf("stat -c %%s %s", ssh.ShellEscape(archiveFile)))
	if sizeErr != nil || sizeCode != 0 {
		return "", cleanupCreatedArchive(fmt.Errorf("backup was created but its size could not be read: %s %v", strings.TrimSpace(sizeStderr), sizeErr))
	}
	sizeBytes, parseErr := strconv.ParseInt(strings.TrimSpace(sizeOut), 10, 64)
	if parseErr != nil || sizeBytes <= 0 {
		return "", cleanupCreatedArchive(fmt.Errorf("backup archive has invalid size %q: %v", strings.TrimSpace(sizeOut), parseErr))
	}

	// Ensure readable permissions on the created archive.
	if _, chmodStderr, chmodCode, chmodErr := s.execCmd(ctx, client, backupArchivePermissionsCommand(archiveFile)); chmodErr != nil || chmodCode != 0 {
		return "", cleanupCreatedArchive(fmt.Errorf("backup was created but permissions could not be set: %s %v", strings.TrimSpace(chmodStderr), chmodErr))
	}

	// Verify archive integrity immediately after creation.
	logger.SetStep("verifying_archive_integrity", 60)
	if err := CheckArchiveIntegrity(ctx, client, archiveFile); err != nil {
		cleanupErr := cleanupCreatedArchive(fmt.Errorf("созданный архив поврежден или не может быть прочитан: %w", err))
		logger.Error(fmt.Sprintf("Созданный архив не прошел проверку целостности: %v", cleanupErr))
		return "", cleanupErr
	}
	logger.Info("Проверка целостности архива успешно пройдена (tar/gzip check OK).")

	logger.Info(fmt.Sprintf("Архив успешно создан: %s (размер: %d байт)", archiveFile, sizeBytes))
	logger.SetStep("applying_retention_policy", 80)

	// Persist the newly verified archive before retention can remove any older copy.
	record := &db.BackupRecord{
		ID:          uuid.New().String(),
		ServerID:    task.ServerID,
		BackupType:  req.BackupType,
		TargetName:  req.TargetName,
		Destination: req.Destination,
		FilePath:    archiveFile,
		SizeBytes:   sizeBytes,
		Status:      "completed",
		Offsite:     false,
		Verified:    true,
		CreatedAt:   time.Now(),
	}
	if err := s.Database.SaveBackup(ctx, record); err != nil {
		return "", cleanupCreatedArchive(fmt.Errorf("backup archive was created and verified at %s, but its local record could not be saved: %w", archiveFile, err))
	}

	// Safe retention policy scoped to the same target & backup type.
	if req.RetentionDays > 0 {
		existingBackups, listErr := s.Database.ListBackups(ctx, task.ServerID)
		if listErr != nil {
			logger.Warn(fmt.Sprintf("Ротация пропущена: не удалось загрузить список резервных копий: %v", listErr))
		} else {
			cutoff := time.Now().Add(-time.Duration(req.RetentionDays) * 24 * time.Hour)
			var toDelete []*db.BackupRecord
			targetCount := 0
			seenPaths := make(map[string]struct{})
			retentionCheckFailed := false
			for _, b := range existingBackups {
				if b == nil || b.TargetName != req.TargetName || b.BackupType != req.BackupType {
					continue
				}
				if !backupBelongsToRetentionServer(b, task.ServerID) {
					logger.Warn(fmt.Sprintf("Ротация пропускает запись %s: она принадлежит серверу %s.", b.ID, b.ServerID))
					continue
				}
				if b.FilePath == "" {
					logger.Warn(fmt.Sprintf("Ротация не учитывает запись %s: путь архива отсутствует.", b.ID))
					continue
				}
				if _, duplicate := seenPaths[b.FilePath]; duplicate {
					continue
				}
				seenPaths[b.FilePath] = struct{}{}
				if pathErr := ssh.ValidateRemotePath(b.FilePath, false); pathErr != nil {
					logger.Warn(fmt.Sprintf("Ротация не может проверить копию с некорректным путём %q: %v; удаление других копий отменено.", b.FilePath, pathErr))
					retentionCheckFailed = true
					continue
				}
				if b.FilePath != archiveFile {
					presenceCmd, presenceErr := buildBackupArchivePresenceCommand(b.FilePath)
					if presenceErr != nil {
						retentionCheckFailed = true
						logger.Warn(fmt.Sprintf("Ротация не может проверить копию %s: %v", b.FilePath, presenceErr))
						continue
					}
					presenceOut, presenceStderr, presenceCode, presenceExecErr := s.execCmd(ctx, client, presenceCmd)
					if presenceExecErr != nil || presenceCode != 0 {
						retentionCheckFailed = true
						logger.Warn(fmt.Sprintf("Ротация остановлена: не удалось проверить архив %s (exit %d): %s %v", b.FilePath, presenceCode, strings.TrimSpace(presenceStderr), presenceExecErr))
						continue
					}
					switch strings.TrimSpace(presenceOut) {
					case "present":
					case "missing":
						logger.Warn(fmt.Sprintf("Ротация не учитывает устаревшую запись %s: файл отсутствует или пуст.", b.FilePath))
						continue
					default:
						retentionCheckFailed = true
						logger.Warn(fmt.Sprintf("Ротация получила неожиданный ответ при проверке %s: %q", b.FilePath, strings.TrimSpace(presenceOut)))
						continue
					}
				}
				// Count unique, confirmed physical archives for this server only.
				// Stale DB rows and duplicate paths must not make the last copy deletable.
				targetCount++
				if b.CreatedAt.Before(cutoff) && b.FilePath != archiveFile {
					toDelete = append(toDelete, b)
				}
			}
			if retentionCheckFailed {
				logger.Warn("Ротация пропущена: не удалось достоверно проверить все резервные копии; существующие файлы сохранены.")
			} else if targetCount <= 1 {
				logger.Info("Ротация пропущена: на сервере осталась единственная копия для этой цели, она защищена от удаления.")
			} else {
				deletedCount := 0
				for _, b := range toDelete {
					if targetCount-deletedCount <= 1 {
						break
					}
					if b.FilePath != "" {
						_, removeStderr, removeCode, removeErr := s.execCmd(ctx, client, fmt.Sprintf("rm -f -- %s && test ! -e %s", ssh.ShellEscape(b.FilePath), ssh.ShellEscape(b.FilePath)))
						if removeErr != nil || removeCode != 0 {
							logger.Warn(fmt.Sprintf("Не удалось удалить старую копию %s: %s %v (exit %d); запись сохранена.", b.FilePath, strings.TrimSpace(removeStderr), removeErr, removeCode))
							continue
						}
					}
					// Count the physical removal before deleting metadata so a DB
					// failure cannot cause the retention loop to remove extra copies.
					deletedCount++
					if deleteErr := s.Database.DeleteBackup(ctx, b.ID); deleteErr != nil {
						logger.Warn(fmt.Sprintf("Файл старой копии %s удалён, но запись БД %s не удалена: %v", b.FilePath, b.ID, deleteErr))
						continue
					}
				}
				logger.Info(fmt.Sprintf("Применена политика хранения: удалено %d копий старше %d дней.", deletedCount, req.RetentionDays))
			}
		}
	}

	logger.SetStep("completed", 100)
	logger.Info(fmt.Sprintf("Создание бэкапа %s успешно завершено.", path.Base(archiveFile)))
	return fmt.Sprintf("Backup created: %s (%d bytes)", archiveFile, sizeBytes), nil
}

func (s *Service) handleBackupRestoreTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	if task.ServerID == "" {
		return "", fmt.Errorf("task has no associated server")
	}
	client, serverRecord, err := s.GetSSHClient(ctx, task.ServerID)
	if err != nil {
		return "", err
	}

	var req RestoreBackupRequest
	if err := json.Unmarshal([]byte(task.Payload), &req); err != nil {
		return "", fmt.Errorf("invalid payload: %w", err)
	}

	logger.Info(fmt.Sprintf("Запуск восстановления из архива %s...", req.FilePath))
	logger.SetStep("inspecting_archive_safety", 15)

	// Preflight inspection of archive contents.
	inspection, err := InspectArchive(ctx, client, req.FilePath)
	if err != nil {
		return "", fmt.Errorf("не удалось прочитать структуру архива: %w", err)
	}
	if !inspection.IntegrityPassed {
		return "", fmt.Errorf("архив повреждён или обрезан: %s", inspection.ErrorMessage)
	}

	// System-path approval must never permit archive links, devices or traversal paths.
	if inspection.UnsafeEntries {
		details := strings.Join(inspection.UnsafeEntryDetails, "; ")
		return "", fmt.Errorf("restore blocked: archive contains symbolic links, hard links or special files that are not safe to extract: %s", details)
	}
	if inspection.UnsafePaths {
		details := strings.Join(inspection.UnsafePathDetails, "; ")
		return "", fmt.Errorf("restore blocked: archive contains absolute paths or path traversal entries: %s", details)
	}

	// Verify dangerous system paths.
	if inspection.HasSystemPaths && !req.AllowSystemPaths {
		dangerousList := strings.Join(inspection.DangerousPaths, ", ")
		logger.Error(fmt.Sprintf("Отказ восстановления: обнаружены системные пути (%s)", dangerousList))
		return "", fmt.Errorf("восстановление заблокировано политикой безопасности TameStack: архив содержит критические системные пути (%s). Для распаковки требуется явное согласие 'Разрешить системные пути'", dangerousList)
	}

	if req.DryRun {
		logger.Info(fmt.Sprintf("Режим DryRun (проверка): архив корректен, содержит %d файлов. Восстановление не производилось.", inspection.TotalEntries))
		return fmt.Sprintf("Архив проверен (dry-run): %d файлов, целостность OK", inspection.TotalEntries), nil
	}

	logger.SetStep("restoring_archive", 40)
	var cmd string
	var restoreDestDir string
	var restoreStageDir string
	var restoreBackupDir string
	var linkedDBSnapshotPath string
	var linkedDBName string
	linkedSiteDatabase := inspection.ContainsDBDump && inspection.DBDumpName != "" && req.TargetType == "site" && req.TargetName != "" && req.TargetName != "all"

	var mysqlDefaultsFile string
	var detectedMySQLCommand string
	var detectedMySQLRawCommand string
	var linkedMySQLCommand string
	mysqlDetected := false
	getMySQLCommand := func() (string, error) {
		if mysqlDetected {
			return detectedMySQLCommand, nil
		}
		serverPassword := ""
		if serverRecord != nil && serverRecord.EncryptedSecret != "" {
			if s.Vault == nil {
				return "", fmt.Errorf("cannot decrypt server credentials for MySQL restore: vault is unavailable")
			}
			password, decryptErr := s.Vault.Decrypt(serverRecord.EncryptedSecret)
			if decryptErr != nil {
				return "", fmt.Errorf("cannot decrypt server credentials for MySQL restore: %w", decryptErr)
			}
			serverPassword = password
		}
		command, defaultsFile, detectErr := databaseModule.DetectMySQLClientCmd(ctx, client, serverPassword)
		mysqlDefaultsFile = defaultsFile
		detectedMySQLRawCommand = command
		if detectErr != nil {
			return "", fmt.Errorf("failed to detect MySQL client for restore: %w", detectErr)
		}
		detectedMySQLCommand, requiresSudo, buildErr := databaseModule.BuildMySQLClientCommand(command)
		if buildErr != nil {
			return "", fmt.Errorf("invalid MySQL client command for restore: %w", buildErr)
		}
		if requiresSudo {
			detectedMySQLCommand = "run_sudo " + detectedMySQLCommand
		}
		mysqlDetected = true
		return detectedMySQLCommand, nil
	}
	defer func() {
		if mysqlDefaultsFile == "" {
			return
		}
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if cleanupErr := databaseModule.CleanupMySQLDefaultsFile(cleanupCtx, client, mysqlDefaultsFile); cleanupErr != nil {
			logger.Warn(fmt.Sprintf("Не удалось удалить временный файл учётных данных MySQL после восстановления: %v", cleanupErr))
		}
	}()

	if strings.HasSuffix(req.FilePath, ".sql.gz") {
		dbName := req.DatabaseName
		if dbName == "" {
			dbName = req.TargetName
		}
		if dbName != "" && dbName != "all" {
			if err := ssh.ValidateIdent(dbName, "database name"); err != nil {
				return "", err
			}
		}
		mysqlCommand, detectErr := getMySQLCommand()
		if detectErr != nil {
			return "", detectErr
		}
		tmpSQL := fmt.Sprintf("/tmp/.tamestack-restore-%s.sql", uuid.New().String())
		cmd = buildSQLRestoreCommand(req.FilePath, tmpSQL, mysqlCommand, dbName)
	} else if strings.HasSuffix(req.FilePath, ".tar.gz") || strings.HasSuffix(req.FilePath, ".tgz") {
		destDir := ""
		if req.TargetType == "site" && req.TargetName != "" {
			// Site target names are domains used to build the docroot path.
			if err := ssh.ValidateHostToken(req.TargetName); err != nil {
				return "", err
			}
			destDir = "/var/www/" + req.TargetName
			if req.TargetDirectory != "" {
				destDir = req.TargetDirectory
			}
		} else if req.TargetDirectory != "" {
			destDir = req.TargetDirectory
		}
		if destDir == "" {
			return "", fmt.Errorf("не указана целевая директория распаковки: архив не будет извлечён в /")
		}
		if err := ValidateRestoreDestination(destDir, req.AllowSystemPaths); err != nil {
			return "", err
		}
		// Lexical validation alone is insufficient: an apparently safe path can
		// traverse a symlink into /etc, /usr or another protected system tree.
		restoreDestDir, err = resolveRestoreDestination(ctx, client, destDir, req.AllowSystemPaths)
		if err != nil {
			return "", err
		}
		destDir = restoreDestDir
		if linkedSiteDatabase {
			if base := path.Base(inspection.DBDumpName); base != inspection.DBDumpName || base == "." || base == "/" {
				return "", fmt.Errorf("имя дампа в архиве недопустимо: %s", inspection.DBDumpName)
			}
			linkedDBName = strings.ReplaceAll(strings.ReplaceAll(req.TargetName, ".", "_"), "-", "_")
			if err := ssh.ValidateIdent(linkedDBName, "database name"); err != nil {
				return "", err
			}
		}
		restoreStageDir = "/tmp/.tamestack-restore-" + uuid.NewString()
		archiveRoot := "."
		if req.TargetType == "site" && req.TargetName != "all" {
			archiveRoot, err = siteArchiveRoot(inspection)
			if err != nil {
				return "", err
			}
		}
		keepStageForDatabase := linkedSiteDatabase
		if req.TargetType == "site" && req.TargetName != "all" {
			restoreBackupDir = destDir + ".tamestack-restore-backup-" + uuid.NewString()
			cmd = buildTransactionalSiteRestoreCommand(req.FilePath, restoreStageDir, archiveRoot, destDir, restoreBackupDir, !keepStageForDatabase)
		} else {
			cmd = buildStagedTarRestoreCommand(req.FilePath, restoreStageDir, archiveRoot, destDir, !keepStageForDatabase)
		}
	} else {
		return "", fmt.Errorf("неподдерживаемый формат архива: %s", req.FilePath)
	}

	// Resolve database client and credentials before replacing any site files.
	// A failed preflight must leave the current DocumentRoot untouched.
	if linkedSiteDatabase {
		linkedMySQLCommand, err = getMySQLCommand()
		if err != nil {
			return "", fmt.Errorf("cannot prepare linked database restore; site files were not changed: %w", err)
		}
		linkedDBSnapshotPath = "/tmp/.tamestack-db-rollback-" + uuid.NewString() + ".sql"
		snapshotCmd, snapshotErr := buildDatabaseRollbackSnapshotCommand(detectedMySQLRawCommand, linkedDBName, linkedDBSnapshotPath)
		if snapshotErr != nil {
			return "", fmt.Errorf("cannot prepare database rollback snapshot; site files were not changed: %w", snapshotErr)
		}
		_, snapshotStderr, snapshotCode, snapshotExecErr := s.execCmd(ctx, client, snapshotCmd)
		if snapshotExecErr != nil || snapshotCode != 0 {
			return "", fmt.Errorf("cannot create database rollback snapshot for %s; site files were not changed (exit %d): %s %v", linkedDBName, snapshotCode, strings.TrimSpace(snapshotStderr), snapshotExecErr)
		}
	}

	stdout, stderr, code, err := s.execCmd(ctx, client, cmd)
	if err != nil || code != 0 {
		return "", buildRestoreCommandFailureError(stdout, stderr, code, err, restoreBackupDir != "", linkedSiteDatabase, linkedDBSnapshotPath, restoreBackupDir)
	}

	// If the archive contained a database dump alongside site files, import it into the database.
	if linkedSiteDatabase {
		logger.SetStep("restoring_linked_database", 75)
		if base := path.Base(inspection.DBDumpName); base != inspection.DBDumpName || base == "." || base == "/" {
			return "", fmt.Errorf("имя дампа в архиве недопустимо: %s", inspection.DBDumpName)
		}
		if restoreDestDir == "" {
			return "", fmt.Errorf("internal error: resolved restore destination is missing")
		}
		dumpFilePath := path.Join(restoreStageDir, inspection.DBDumpName)
		if err := ssh.ValidateRemotePath(dumpFilePath, false); err != nil {
			return "", err
		}
		importCmd := buildSQLFileImportCommand(dumpFilePath, linkedMySQLCommand, linkedDBName)
		stdout, stderr, code, err := s.execCmd(ctx, client, importCmd)
		if err != nil || code != 0 {
			dbRollbackCmd := buildDatabaseRollbackRestoreCommand(linkedMySQLCommand, linkedDBSnapshotPath)
			_, dbRollbackStderr, dbRollbackCode, dbRollbackErr := s.execCmd(ctx, client, dbRollbackCmd)
			dbRollbackOK := dbRollbackErr == nil && dbRollbackCode == 0
			var siteRollbackErr error
			if restoreBackupDir != "" {
				rollbackCmd := buildSiteRestoreRollbackCommand(restoreDestDir, restoreBackupDir)
				_, rollbackStderr, rollbackCode, rollbackErr := s.execCmd(ctx, client, rollbackCmd)
				if rollbackErr != nil || rollbackCode != 0 {
					siteRollbackErr = fmt.Errorf("site rollback failed (exit %d): %s %v; previous site may remain at %s", rollbackCode, strings.TrimSpace(rollbackStderr), rollbackErr, restoreBackupDir)
				}
			}
			// Preserve the rollback snapshot on every failed restore. Even when the
			// database rollback succeeds, a site rollback may fail and require manual recovery.
			return "", fmt.Errorf("database restore failed for %s; database rollback success=%t (exit %d): %s %v; %v; original SQL dump retained at %s; rollback snapshot: %s; import output: %s %s %v", linkedDBName, dbRollbackOK, dbRollbackCode, strings.TrimSpace(dbRollbackStderr), dbRollbackErr, siteRollbackErr, dumpFilePath, linkedDBSnapshotPath, stdout, stderr, err)
		}
		logger.Info(fmt.Sprintf("Дамп базы данных %s успешно применен.", linkedDBName))
		cleanupPaths := []string{restoreStageDir, linkedDBSnapshotPath}
		if restoreBackupDir != "" {
			cleanupPaths = append(cleanupPaths, restoreBackupDir)
		}
		for _, cleanupPath := range cleanupPaths {
			cleanupCommand := buildRestoreCleanupCommand(cleanupPath, cleanupPath == linkedDBSnapshotPath && strings.HasPrefix(detectedMySQLCommand, "run_sudo "))
			if _, cleanupStderr, cleanupCode, cleanupErr := s.execCmd(ctx, client, cleanupCommand); cleanupErr != nil || cleanupCode != 0 {
				return "", fmt.Errorf("database and site restore completed, but temporary path %s could not be removed (exit %d): %s %v", cleanupPath, cleanupCode, strings.TrimSpace(cleanupStderr), cleanupErr)
			}
		}
	}

	if restoreBackupDir != "" && !(inspection.ContainsDBDump && inspection.DBDumpName != "" && req.TargetType == "site") {
		if _, cleanupStderr, cleanupCode, cleanupErr := s.execCmd(ctx, client, "rm -rf -- "+ssh.ShellEscape(restoreBackupDir)); cleanupErr != nil || cleanupCode != 0 {
			return "", fmt.Errorf("site restore completed, but previous site backup %s could not be removed (exit %d): %s %v", restoreBackupDir, cleanupCode, strings.TrimSpace(cleanupStderr), cleanupErr)
		}
	}
	logger.SetStep("completed", 100)
	logger.Info("Архив успешно восстановлен.")
	return "Restore completed successfully", nil
}
