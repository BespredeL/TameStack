package security

import (
	"context"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tamestack/internal/db"
	"tamestack/internal/ssh"

	"github.com/google/uuid"
)
const quarantineBaseDir = "/var/tmp/.tamestack_quarantine"

// QuarantineScannedFile moves a suspicious file into an isolated quarantine directory with 0000 permissions.
func (s *Service) QuarantineScannedFile(ctx context.Context, serverID, filePath, reasons string) (*FileSecurityQuarantineItem, error) {
	rawPath := strings.TrimSpace(filePath)
	if err := validateSafeFilePath(rawPath); err != nil {
		return nil, err
	}
	cleanPath := path.Clean(rawPath)
	client, _, err := s.getSSHClient(ctx, serverID)
	if err != nil {
		return nil, err
	}
	realPath, _, realCode, realErr := client.NewCommandWithArgs("realpath", "-e", "--", cleanPath).WithSudo().Exec(ctx)
	if realErr != nil || realCode != 0 || strings.TrimSpace(string(realPath)) != cleanPath {
		return nil, fmt.Errorf("путь содержит символьную ссылку, не существует или не является каноническим")
	}

	id := uuid.New().String()
	qName := fmt.Sprintf("%s_%s", id, path.Base(cleanPath))
	qPath := path.Join(quarantineBaseDir, qName)

	metaOut, _, metaCode, metaErr := client.NewCommandWithArgs("stat", "-c", "%a|%u:%g|%s", "--", cleanPath).WithSudo().Exec(ctx)
	if metaErr != nil || metaCode != 0 {
		return nil, fmt.Errorf("не удалось прочитать метаданные файла перед карантином: %s %v", strings.TrimSpace(string(metaOut)), metaErr)
	}
	metaParts := strings.Split(strings.TrimSpace(string(metaOut)), "|")
	if len(metaParts) != 3 {
		return nil, fmt.Errorf("сервер вернул некорректные метаданные файла: %q", strings.TrimSpace(string(metaOut)))
	}
	perm, owner := metaParts[0], metaParts[1]
	sizeBytes, parseErr := strconv.ParseInt(metaParts[2], 10, 64)
	if parseErr != nil || sizeBytes < 0 {
		return nil, fmt.Errorf("сервер вернул некорректный размер файла: %q", metaParts[2])
	}
	if !regexp.MustCompile(`^[0-7]{3,4}$`).MatchString(perm) {
		return nil, fmt.Errorf("сервер вернул некорректные права файла: %q", perm)
	}

	rec := &db.FileSecurityQuarantineRecord{
		ID: id, ServerID: serverID, OriginalPath: cleanPath, QuarantinePath: qPath,
		Permissions: perm, Owner: owner, SizeBytes: sizeBytes,
		Reasons: strings.TrimSpace(reasons), CreatedAt: time.Now(),
	}
	// Persist recovery metadata before the remote side effect. This closes the window
	// where a successful move followed by a DB failure could orphan the quarantined file.
	if err := s.database.SaveFileSecurityQuarantine(ctx, rec); err != nil {
		return nil, err
	}

	cmd := fmt.Sprintf(`set -eu
SRC=%s
DST=%s
QDIR=%s
if [ -L "$SRC" ] || [ ! -f "$SRC" ]; then
  echo "FILE_NOT_FOUND_OR_SYMLINK" >&2
  exit 2
fi
if [ -e "$QDIR" ]; then
  owner=$(stat -c %%u -- "$QDIR" 2>/dev/null || echo "")
  mode=$(stat -c %%a -- "$QDIR" 2>/dev/null || echo "")
  if [ "$owner" != "0" ] || [ "$mode" != "700" ]; then
    echo "QUARANTINE_DIR_UNSAFE" >&2
    exit 6
  fi
else
  mkdir -m 700 -- "$QDIR"
  chown root:root -- "$QDIR"
fi
mv -- "$SRC" "$DST"
if ! chmod 000 -- "$DST"; then
  if mv -- "$DST" "$SRC"; then
    exit 4
  fi
  echo "ROLLBACK_FAILED" >&2
  exit 5
fi
printf 'QUARANTINED\\n'`,
		ssh.ShellEscape(cleanPath), ssh.ShellEscape(qPath), ssh.ShellEscape(quarantineBaseDir),
	)
	if _, moveErr := s.execCmd(ctx, client, cmd); moveErr != nil {
		// If the command result is ambiguous, keep the recovery row. Remove it only
		// when the server positively confirms that the destination does not exist.
		_, _, checkCode, checkErr := client.NewCommandWithArgs("test", "-e", qPath).WithSudo().Exec(ctx)
		if checkErr == nil && checkCode != 0 {
			if deleteErr := s.database.DeleteFileSecurityQuarantine(ctx, id); deleteErr != nil {
				return nil, fmt.Errorf("quarantine move failed: %v; recovery record cleanup failed: %w", moveErr, deleteErr)
			}
		}
		return nil, fmt.Errorf("не удалось переместить файл в карантин (recovery id %s): %w", id, moveErr)
	}

	return &FileSecurityQuarantineItem{
		ID: rec.ID, ServerID: rec.ServerID, OriginalPath: rec.OriginalPath,
		QuarantinePath: rec.QuarantinePath, Permissions: rec.Permissions,
		Owner: rec.Owner, SizeBytes: rec.SizeBytes, FormattedSize: formatByteSize(rec.SizeBytes),
		Reasons: rec.Reasons, CreatedAt: rec.CreatedAt.Format("2006-01-02 15:04"),
	}, nil
}

// ListQuarantinedFiles returns all quarantined files for a server.
func (s *Service) ListQuarantinedFiles(ctx context.Context, serverID string) ([]FileSecurityQuarantineItem, error) {
	records, err := s.database.ListFileSecurityQuarantine(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]FileSecurityQuarantineItem, 0, len(records))
	for _, r := range records {
		out = append(out, FileSecurityQuarantineItem{
			ID:             r.ID,
			ServerID:       r.ServerID,
			OriginalPath:   r.OriginalPath,
			QuarantinePath: r.QuarantinePath,
			Permissions:    r.Permissions,
			Owner:          r.Owner,
			SizeBytes:      r.SizeBytes,
			FormattedSize:  formatByteSize(r.SizeBytes),
			Reasons:        r.Reasons,
			CreatedAt:      r.CreatedAt.Format("2006-01-02 15:04"),
		})
	}
	return out, nil
}

// RestoreQuarantinedFile restores a quarantined file back to its original path and permissions.
func isAllowedQuarantinePath(p string) bool {
	clean := path.Clean(p)
	if clean != p || !path.IsAbs(clean) {
		return false
	}
	return path.Dir(clean) == quarantineBaseDir ||
		strings.HasPrefix(clean, "/var/lib/TameStack/quarantine/") &&
			len(strings.TrimPrefix(clean, "/var/lib/TameStack/quarantine/")) > 0
}

func (s *Service) RestoreQuarantinedFile(ctx context.Context, id string) error {
	rec, err := s.database.GetFileSecurityQuarantine(ctx, id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("запись карантина не найдена")
	}
	if err := validateSafeFilePath(rec.OriginalPath); err != nil {
		return fmt.Errorf("unsafe original quarantine path: %w", err)
	}
	if !isAllowedQuarantinePath(rec.QuarantinePath) {
		return fmt.Errorf("unsafe quarantine destination path")
	}
	client, _, err := s.getSSHClient(ctx, rec.ServerID)
	if err != nil {
		return err
	}
	perm := rec.Permissions
	if perm == "" {
		perm = "644"
	}
	if err := ssh.ValidateChmodMode(perm); err != nil {
		return fmt.Errorf("некорректные сохранённые права файла: %w", err)
	}
	owner := rec.Owner
	if owner == "" {
		owner = "root:root"
	}
	origDir := path.Dir(rec.OriginalPath)
	cmd := fmt.Sprintf(`set -eu
Q=%s
ORIG=%s
DIR=%s
OWNER=%s
MODE=%s
[ -f "$Q" ] || { echo "QUARANTINE_FILE_NOT_FOUND" >&2; exit 2; }
[ ! -e "$ORIG" ] || { echo "RESTORE_DESTINATION_EXISTS" >&2; exit 3; }
mkdir -p -- "$DIR"
mv -- "$Q" "$ORIG"
if ! chown -- "$OWNER" "$ORIG" || ! chmod "$MODE" "$ORIG"; then
  if mv -- "$ORIG" "$Q"; then
    if chmod 000 -- "$Q"; then
      exit 4
    fi
    echo "RESTORE_ROLLBACK_PERMISSION_FAILED" >&2
    exit 6
  fi
  echo "RESTORE_ROLLBACK_FAILED" >&2
  exit 5
fi
printf 'RESTORED\\n'`,
		ssh.ShellEscape(rec.QuarantinePath), ssh.ShellEscape(rec.OriginalPath),
		ssh.ShellEscape(origDir), ssh.ShellEscape(owner), ssh.ShellEscape(perm),
	)
	if _, err := s.execCmd(ctx, client, cmd); err != nil {
		return fmt.Errorf("не удалось восстановить файл из карантина: %w", err)
	}
	if err := s.database.DeleteFileSecurityQuarantine(ctx, id); err != nil {
		rollback := fmt.Sprintf(`set -eu
ORIG=%s
Q=%s
mv -- "$ORIG" "$Q"
chmod 000 -- "$Q"`,
			ssh.ShellEscape(rec.OriginalPath), ssh.ShellEscape(rec.QuarantinePath))
		if _, rollbackErr := s.execCmd(ctx, client, rollback); rollbackErr != nil {
			return fmt.Errorf("file restored but quarantine record deletion failed: %v; move-back failed: %w", err, rollbackErr)
		}
		return fmt.Errorf("file restored but quarantine record deletion failed; file was returned to quarantine: %w", err)
	}
	return nil
}

// DeleteQuarantinedFile permanently deletes a quarantined file from the server and DB.
func (s *Service) DeleteQuarantinedFile(ctx context.Context, id string) error {
	rec, err := s.database.GetFileSecurityQuarantine(ctx, id)
	if err != nil {
		return err
	}
	if rec == nil {
		return fmt.Errorf("запись карантина не найдена")
	}
	if !isAllowedQuarantinePath(rec.QuarantinePath) {
		return fmt.Errorf("unsafe quarantine destination path")
	}

	client, _, err := s.getSSHClient(ctx, rec.ServerID)
	if err != nil {
		return err
	}

	cmd := fmt.Sprintf("rm -f %s", ssh.ShellEscape(rec.QuarantinePath))
	if _, err := s.execCmd(ctx, client, cmd); err != nil {
		return fmt.Errorf("не удалось удалить файл из карантина: %w", err)
	}

	return s.database.DeleteFileSecurityQuarantine(ctx, id)
}

// ListFileSecurityHistory returns recent scan and snapshot comparison history entries.
func (s *Service) ListFileSecurityHistory(ctx context.Context, serverID string) ([]FileSecurityHistoryItem, error) {
	records, err := s.database.ListFileSecurityHistory(ctx, serverID, 30)
	if err != nil {
		return nil, err
	}
	out := make([]FileSecurityHistoryItem, 0, len(records))
	for _, r := range records {
		out = append(out, FileSecurityHistoryItem{
			ID:          r.ID,
			ServerID:    r.ServerID,
			ScanType:    r.ScanType,
			BasePath:    r.BasePath,
			Summary:     r.Summary,
			ThreatCount: r.ThreatCount,
			FilesCount:  r.FilesCount,
			DurationMs:  r.DurationMs,
			CreatedAt:   r.CreatedAt.Format("2006-01-02 15:04"),
		})
	}
	return out, nil
}

// DeleteFileSecurityHistory deletes a history entry by ID.
func (s *Service) DeleteFileSecurityHistory(ctx context.Context, id string) error {
	return s.database.DeleteFileSecurityHistory(ctx, id)
}


