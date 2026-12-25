package siteaudit

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"tamestack/internal/db"
	"tamestack/internal/ssh"
	"tamestack/internal/tasks"

	"github.com/google/uuid"
)

type quarantinePayload struct {
	SiteID string `json:"site_id"`
	Path   string `json:"path"`
}

// Quarantine queues a move of one file out of the document root.
func (s *Service) Quarantine(ctx context.Context, siteID, relPath string) (*db.TaskRecord, error) {
	if err := validateRelative(relPath); err != nil {
		return nil, err
	}
	site, err := s.database.GetSite(ctx, siteID)
	if err != nil {
		return nil, err
	}
	if site == nil || site.DocumentRoot == "" || site.DocumentRoot == "/" {
		return nil, fmt.Errorf("у сайта отсутствует безопасный document root")
	}
	raw, err := json.Marshal(quarantinePayload{SiteID: siteID, Path: relPath})
	if err != nil {
		return nil, err
	}
	return s.engine.Submit(site.ServerID, "site_file_quarantine", "Карантин "+relPath, string(raw))
}

func (s *Service) handleQuarantine(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	var payload quarantinePayload
	if err := json.Unmarshal([]byte(task.Payload), &payload); err != nil {
		return "", err
	}
	if err := validateRelative(payload.Path); err != nil {
		return "", err
	}
	site, err := s.database.GetSite(ctx, payload.SiteID)
	if err != nil {
		return "", err
	}
	if site == nil || !path.IsAbs(site.DocumentRoot) || path.Clean(site.DocumentRoot) != site.DocumentRoot || site.DocumentRoot == "/" {
		return "", fmt.Errorf("у сайта отсутствует безопасный document root")
	}
	if err := ssh.ValidateToken(site.ID, "site id"); err != nil {
		return "", err
	}
	client, err := s.getSSH(ctx, site.ServerID)
	if err != nil {
		return "", err
	}

	id := uuid.New().String()
	destDir := "/var/lib/TameStack/quarantine/" + site.ID
	dest := destDir + "/" + id + "_" + path.Base(payload.Path)
	realRootOut, _, rootCode, rootErr := client.NewCommandWithArgs("realpath", "-e", "--", site.DocumentRoot).WithSudo().Exec(ctx)
	if rootErr != nil || rootCode != 0 {
		return "", fmt.Errorf("не удалось проверить document root: %s %v", strings.TrimSpace(string(realRootOut)), rootErr)
	}
	realRoot := strings.TrimSpace(string(realRootOut))
	expectedSource := path.Join(realRoot, payload.Path)
	realSourceOut, _, sourceCode, sourceErr := client.NewCommandWithArgs("realpath", "-e", "--", expectedSource).WithSudo().Exec(ctx)
	if sourceErr != nil || sourceCode != 0 || strings.TrimSpace(string(realSourceOut)) != expectedSource {
		return "", fmt.Errorf("путь выходит за пределы document root или содержит символьную ссылку")
	}
	src := expectedSource
	metaOut, _, metaCode, metaErr := client.NewCommandWithArgs("stat", "-c", "%a|%u:%g|%s", "--", src).WithSudo().Exec(ctx)
	if metaErr != nil || metaCode != 0 {
		return "", fmt.Errorf("не удалось прочитать метаданные файла: %s %v", strings.TrimSpace(string(metaOut)), metaErr)
	}
	meta := strings.Split(strings.TrimSpace(string(metaOut)), "|")
	if len(meta) != 3 {
		return "", fmt.Errorf("сервер вернул некорректные метаданные файла: %q", strings.TrimSpace(string(metaOut)))
	}
	size, err := strconv.ParseInt(meta[2], 10, 64)
	if err != nil || size < 0 || !regexp.MustCompile(`^[0-7]{3,4}$`).MatchString(meta[0]) {
		return "", fmt.Errorf("сервер вернул некорректные метаданные файла")
	}
	rec := &db.FileSecurityQuarantineRecord{
		ID: id, ServerID: site.ServerID, OriginalPath: src, QuarantinePath: dest,
		Permissions: meta[0], Owner: meta[1], SizeBytes: size,
		Reasons: "Site audit quarantine", CreatedAt: time.Now(),
	}
	// Keep a durable recovery record before the remote move.
	if err := s.database.SaveFileSecurityQuarantine(ctx, rec); err != nil {
		return "", err
	}

	cmd := fmt.Sprintf(`set -eu
SRC=%s
DST=%s
QDIR=%s
if [ -L "$SRC" ] || [ ! -f "$SRC" ]; then
  echo "FILE_NOT_FOUND_OR_SYMLINK" >&2
  exit 2
fi
mkdir -p -- "$QDIR"
chmod 700 -- "$QDIR"
mv -- "$SRC" "$DST"
if ! chmod 000 -- "$DST"; then
  if mv -- "$DST" "$SRC"; then exit 4; fi
  echo "ROLLBACK_FAILED" >&2
  exit 5
fi
printf 'QUARANTINED\\n'`,
		ssh.ShellEscape(src), ssh.ShellEscape(dest), ssh.ShellEscape(destDir))
	logger.Info("Перенос файла в карантин, без запуска содержимого.")
	_, _, code, execErr := client.NewCommand(cmd).WithSudo().Exec(ctx)
	if execErr != nil || code != 0 {
		// Delete the pre-created recovery row only after the server confirms
		// that the destination does not exist. An inconclusive SSH check keeps
		// the row so an operator can investigate and recover the file.
		_, _, existsCode, existsErr := client.NewCommandWithArgs("test", "-e", dest).WithSudo().Exec(ctx)
		if existsErr == nil && existsCode != 0 {
			if deleteErr := s.database.DeleteFileSecurityQuarantine(ctx, id); deleteErr != nil {
				return "", fmt.Errorf("quarantine failed: %v; recovery record cleanup failed: %w", execErr, deleteErr)
			}
		}
		if execErr != nil {
			return "", fmt.Errorf("карантин не выполнен (recovery id %s, exit %d): %w", id, code, execErr)
		}
		return "", fmt.Errorf("карантин не выполнен (recovery id %s, exit %d)", id, code)
	}
	return "Файл перенесён в " + dest, nil
}

func validateRelative(rel string) error {
	if rel == "" || path.IsAbs(rel) || strings.ContainsAny(rel, "\r\n\x00\\") || path.Clean(rel) != rel || rel == "." {
		return fmt.Errorf("путь файла вне каталога сайта")
	}
	for _, segment := range strings.Split(rel, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("путь файла вне каталога сайта")
		}
	}
	return nil
}
