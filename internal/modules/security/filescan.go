package security

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"tamestack/internal/db"
	"tamestack/internal/ssh"
	"tamestack/internal/tasks"
)

var webshellRegexPattern = `eval\s*\(.*(base64_decode|gzinflate|str_rot13|gzuncompress|bzdecompress|hex2bin)|assert\s*\(\s*\$_(POST|GET|REQUEST|COOKIE)|(system|shell_exec|exec|passthru|popen|proc_open|call_user_func|call_user_func_array|create_function)\s*\(.*\$_(POST|GET|REQUEST|COOKIE)|\$_POST\[.+\]\s*\(\s*\$_POST|(c99shell|r57shell|WSO_VERSION|FilesMan|ALFA_DATA|Mini\s*Shell|b374k)|(preg_replace|mb_ereg_replace)\s*\(.*[\x27\x22]/e[\x27\x22]|(auto_prepend_file|auto_append_file)\s*=`

var uploadDirNames = []string{
	"upload", "uploads", "wp-content/uploads", "images", "img", "media", "cache", "tmp", "storage/app/public",
}

var dangerousScriptExtensions = map[string]bool{
	".php": true, ".phtml": true, ".php5": true, ".php7": true, ".phar": true,
	".pht": true, ".sh": true, ".bash": true, ".py": true, ".pl": true, ".cgi": true,
}

// SnapshotManifestEntry represents one file record within a snapshot.
type SnapshotManifestEntry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	Mtime  int64  `json:"mtime"`
	SHA256 string `json:"sha256"`
}

// ScanFiles searches for recently changed and suspicious files.
func (s *Service) ScanFiles(ctx context.Context, req ScanFilesRequest) (*ScanFilesResult, error) {
	return s.ScanFilesWithProgress(ctx, req, nil)
}

// ScanFilesWithProgress searches for recently changed and suspicious files in batches,
// reporting live progress and keeping server load low with nice.
func (s *Service) ScanFilesWithProgress(ctx context.Context, req ScanFilesRequest, onProgress func(ScanProgress)) (*ScanFilesResult, error) {
	return s.scanFilesInternal(ctx, req, onProgress, nil)
}

func (s *Service) scanFilesInternal(ctx context.Context, req ScanFilesRequest, onProgress func(ScanProgress), taskLogger tasks.TaskLogger) (*ScanFilesResult, error) {
	start := time.Now()
	cleanPath := path.Clean(strings.TrimSpace(req.BasePath))
	if cleanPath == "" || cleanPath == "." || !strings.HasPrefix(cleanPath, "/") {
		return nil, fmt.Errorf("укажите корректный абсолютный путь для сканирования (например, /var/www)")
	}
	if cleanPath == "/" {
		return nil, fmt.Errorf("сканирование всего корня файловой системы '/' запрещено в целях производительности")
	}

	client, _, err := s.getSSHClient(ctx, req.ServerID)
	if err != nil {
		return nil, err
	}

	exclusions, _ := s.database.ListFileSecurityExclusions(ctx, req.ServerID)

	var timeArg string
	switch req.TimeRange {
	case "1h":
		timeArg = "-mmin -60"
	case "6h":
		timeArg = "-mmin -360"
	case "24h":
		timeArg = "-mtime -1"
	case "3d":
		timeArg = "-mtime -3"
	case "7d":
		timeArg = "-mtime -7"
	case "14d":
		timeArg = "-mtime -14"
	case "30d":
		timeArg = "-mtime -30"
	case "all":
		timeArg = ""
	default:
		timeArg = "-mtime -1"
	}

	var typeArg string
	switch req.FileTypes {
	case "scripts":
		typeArg = `\( -name "*.php*" -o -name "*.phtml" -o -name "*.js" -o -name "*.sh" -o -name "*.py" -o -name "*.pl" -o -name "*.cgi" -o -name "*.bash" \)`
	case "configs":
		typeArg = `\( -name ".htaccess" -o -name ".user.ini" -o -name "*.conf" -o -name "*.ini" -o -name "*.env" \)`
	case "all":
		typeArg = ""
	default:
		typeArg = `\( -name "*.php*" -o -name "*.phtml" -o -name "*.js" -o -name "*.sh" -o -name "*.py" -o -name "*.pl" -o -name "*.cgi" -o -name "*.bash" \)`
	}

	limit := req.MaxResults
	if limit < 0 || limit > 10000 {
		limit = 0
	}

	if onProgress != nil {
		onProgress(ScanProgress{Phase: "discovering"})
	}

	headClause := ""
	if limit > 0 {
		headClause = fmt.Sprintf(" | head -n %d", limit+1)
	}

	// Uses native GNU find -printf for zero subshell overhead, with stat fallback for BusyBox/BSD.
	findCmd := fmt.Sprintf(
		`TARGET=%s
if [ ! -d "$TARGET" ]; then
  echo "DIR_NOT_FOUND"
  exit 2
fi
(nice -n 19 find "$TARGET" -xdev \( -path '*/vendor/*' -prune -o -path '*/node_modules/*' -prune -o -path '*/.git/*' -prune -o -path '*/cache/*' -prune \) -o -type f %s %s -size -10M -printf '%%p\t%%s\t%%m\t%%u:%%g\t%%Ts\n' 2>/dev/null || nice -n 19 find "$TARGET" -xdev \( -path '*/vendor/*' -prune -o -path '*/node_modules/*' -prune -o -path '*/.git/*' -prune -o -path '*/cache/*' -prune \) -o -type f %s %s -size -10M -exec stat -c '%%n\t%%s\t%%a\t%%U:%%G\t%%Y' {} + 2>/dev/null)%s`,
		ssh.ShellEscape(cleanPath), timeArg, typeArg, timeArg, typeArg, headClause,
	)

	out, err := s.execCmd(ctx, client, findCmd)
	if err != nil {
		if strings.Contains(out, "DIR_NOT_FOUND") {
			return nil, fmt.Errorf("указанный каталог '%s' не существует на сервере", cleanPath)
		}
		return nil, fmt.Errorf("ошибка поиска файлов: %w", err)
	}

	scannedFiles := make([]ScannedFile, 0)
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line == "DIR_NOT_FOUND" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 5 {
			continue
		}
		filePath := parts[0]
		sz, _ := strconv.ParseInt(parts[1], 10, 64)
		perm := parts[2]
		owner := parts[3]
		mtUnix, _ := strconv.ParseInt(parts[4], 10, 64)

		modTimeStr := time.Unix(mtUnix, 0).Format("2006-01-02 15:04:05")

		isExcluded := isPathExcluded(filePath, exclusions)

		scannedFiles = append(scannedFiles, ScannedFile{
			Path:          filePath,
			Size:          sz,
			FormattedSize: formatByteSize(sz),
			ModTime:       modTimeStr,
			Permissions:   perm,
			Owner:         owner,
			ThreatLevel:   string(ThreatClean),
			Reasons:       []string{},
			Snippet:       "",
			IsExcluded:    isExcluded,
		})
	}

	truncated := false
	if limit > 0 && len(scannedFiles) > limit {
		truncated = true
		scannedFiles = scannedFiles[:limit]
	}

	threatCount := 0

	if req.DetectMalware && len(scannedFiles) > 0 {
		var grepCandidates []string
		candidatesMap := make(map[string]*ScannedFile)

		for i := range scannedFiles {
			file := &scannedFiles[i]
			ext := strings.ToLower(path.Ext(file.Path))
			baseName := strings.ToLower(path.Base(file.Path))

			// Heuristic 1: Dangerous script in upload / images directory.
			if isUnderUploadDir(file.Path) && dangerousScriptExtensions[ext] {
				file.ThreatLevel = string(ThreatSuspicious)
				file.Reasons = append(file.Reasons, "Исполняемый скрипт в каталоге пользовательских загрузок/кэша")
			}

			// Heuristic 2: Dangerous permissions 0777 or 0666.
			if strings.HasSuffix(file.Permissions, "777") || strings.HasSuffix(file.Permissions, "666") {
				if file.ThreatLevel == string(ThreatClean) {
					file.ThreatLevel = string(ThreatSuspicious)
				}
				file.Reasons = append(file.Reasons, fmt.Sprintf("Опасные права доступа (%s)", file.Permissions))
			}

			// Heuristic 3: Double extension like file.php.jpg or script.php.bak.
			if strings.Count(baseName, ".") >= 2 {
				parts := strings.Split(baseName, ".")
				for pIdx := 0; pIdx < len(parts)-1; pIdx++ {
					if dangerousScriptExtensions["."+parts[pIdx]] {
						if file.ThreatLevel == string(ThreatClean) {
							file.ThreatLevel = string(ThreatSuspicious)
						}
						file.Reasons = append(file.Reasons, "Двойное расширение (маскировка под неисполняемый файл)")
						break
					}
				}
			}

			if dangerousScriptExtensions[ext] || ext == ".htaccess" || ext == ".ini" || ext == ".js" || isUnderUploadDir(file.Path) {
				grepCandidates = append(grepCandidates, file.Path)
				candidatesMap[file.Path] = file
			}
		}

		// Load active custom heuristic signatures.
		var activeCustomSignatures []*db.FileSecuritySignatureRecord
		if dbSigs, err := s.database.ListFileSecuritySignatures(ctx, req.ServerID); err == nil {
			for _, cs := range dbSigs {
				if cs.Enabled && strings.TrimSpace(cs.Pattern) != "" {
					activeCustomSignatures = append(activeCustomSignatures, cs)
				}
			}
		}

		// Run targeted grep in batches of 100 files with nice -n 19 to avoid overloading the server.
		if len(grepCandidates) > 0 {
			batchSize := 100
			for i := 0; i < len(grepCandidates); i += batchSize {
				if taskLogger != nil {
					if err := taskLogger.WaitIfPaused(ctx); err != nil {
						return nil, fmt.Errorf("сканирование отменено")
					}
				}
				if err := ctx.Err(); err != nil {
					return nil, fmt.Errorf("сканирование отменено")
				}
				end := i + batchSize
				if end > len(grepCandidates) {
					end = len(grepCandidates)
				}
				batch := grepCandidates[i:end]
				batchCtx, batchCancel := context.WithTimeout(ctx, 60*time.Second)

				escapedPaths := make([]string, len(batch))
				for bIdx, p := range batch {
					escapedPaths[bIdx] = ssh.ShellEscape(p)
				}

				grepCmd := fmt.Sprintf(
					"nice -n 19 grep -i -E -n -H -m 2 %s %s 2>/dev/null",
					ssh.ShellEscape(webshellRegexPattern),
					strings.Join(escapedPaths, " "),
				)

				grepOut, _ := s.execCmd(batchCtx, client, grepCmd)
				if grepOut != "" {
					gScanner := newLineScanner(grepOut)
					for gScanner.Scan() {
						gLine := gScanner.Text()
						parts := strings.SplitN(gLine, ":", 3)
						if len(parts) >= 3 {
							matchedPath := parts[0]
							lineNum := parts[1]
							snippet := strings.TrimSpace(parts[2])
							if len(snippet) > 160 {
								snippet = snippet[:160] + "..."
							}

							if f, ok := candidatesMap[matchedPath]; ok {
								f.ThreatLevel = string(ThreatMalicious)
								f.Reasons = appendUnique(f.Reasons, fmt.Sprintf("Обнаружена вредоносная сигнатура (строка %s)", lineNum))
								if f.Snippet == "" {
									f.Snippet = snippet
								}
							}
						}
					}
				}

				for _, cs := range activeCustomSignatures {
					csGrepCmd := fmt.Sprintf(
						"grep -i -E -n -H -m 2 %s %s 2>/dev/null",
						ssh.ShellEscape(cs.Pattern),
						strings.Join(escapedPaths, " "),
					)
					csOut, _ := s.execCmd(ctx, client, csGrepCmd)
					if csOut != "" {
						csScanner := newLineScanner(csOut)
						for csScanner.Scan() {
							csLine := csScanner.Text()
							parts := strings.SplitN(csLine, ":", 3)
							if len(parts) >= 3 {
								matchedPath := parts[0]
								lineNum := parts[1]
								snippet := strings.TrimSpace(parts[2])
								if len(snippet) > 160 {
									snippet = snippet[:160] + "..."
								}
								if f, ok := candidatesMap[matchedPath]; ok {
									if cs.ThreatLevel == string(ThreatMalicious) {
										f.ThreatLevel = string(ThreatMalicious)
									} else if f.ThreatLevel != string(ThreatMalicious) {
										f.ThreatLevel = string(ThreatSuspicious)
									}
									f.Reasons = appendUnique(f.Reasons, fmt.Sprintf("Сигнатура \"%s\" (строка %s)", cs.Name, lineNum))
									if f.Snippet == "" {
										f.Snippet = snippet
									}
								}
							}
						}
					}
				}

				// Check for hidden PHP tags inside image files.
				imgCheckCmd := fmt.Sprintf(
					"grep -l -m 1 -E '(<\\?php|<\\?=)' %s 2>/dev/null",
					strings.Join(escapedPaths, " "),
				)
				imgOut, _ := s.execCmd(ctx, client, imgCheckCmd)
				if imgOut != "" {
					for _, p := range strings.Split(strings.TrimSpace(imgOut), "\n") {
						p = strings.TrimSpace(p)
						if p == "" {
							continue
						}
						ext := strings.ToLower(path.Ext(p))
						if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".gif" || ext == ".ico" || ext == ".webp" {
							if f, ok := candidatesMap[p]; ok {
								f.ThreatLevel = string(ThreatMalicious)
								f.Reasons = appendUnique(f.Reasons, "PHP-код внедрён внутрь графического файла")
							}
						}
					}
				}

				// Check for abnormally long single lines (>4000 chars) in PHP scripts (common in obfuscated droppers).
				var phpPaths []string
				for _, p := range batch {
					ext := strings.ToLower(path.Ext(p))
					if ext == ".php" || ext == ".phtml" || ext == ".php5" || ext == ".php7" || ext == ".phar" {
						phpPaths = append(phpPaths, ssh.ShellEscape(p))
					}
				}
				if len(phpPaths) > 0 {
					longLineCmd := fmt.Sprintf(
						`awk 'length > 4000 {print FILENAME ":" FNR; nextfile}' %s 2>/dev/null`,
						strings.Join(phpPaths, " "),
					)
					longOut, _ := s.execCmd(ctx, client, longLineCmd)
					if longOut != "" {
						for _, line := range strings.Split(longOut, "\n") {
							parts := strings.SplitN(strings.TrimSpace(line), ":", 2)
							if len(parts) == 2 {
								if f, ok := candidatesMap[parts[0]]; ok {
									if f.ThreatLevel == string(ThreatClean) {
										f.ThreatLevel = string(ThreatSuspicious)
									}
									f.Reasons = appendUnique(f.Reasons, fmt.Sprintf("Аномально длинная строка (>4000 символов, строка %s)", parts[1]))
								}
							}
						}
					}
				}

				if onProgress != nil || taskLogger != nil {
					threatsSoFar := 0
					for _, f := range scannedFiles {
						if f.ThreatLevel != string(ThreatClean) {
							threatsSoFar++
						}
					}
					if onProgress != nil {
						onProgress(ScanProgress{
							Phase:        "scanning",
							Scanned:      end,
							Total:        len(grepCandidates),
							ThreatsFound: threatsSoFar,
						})
					}
					if taskLogger != nil {
						pct := 10 + int(float64(end)/float64(len(grepCandidates))*85.0)
						taskLogger.SetStep(fmt.Sprintf("Проверка файлов: %d / %d (угроз: %d)", end, len(grepCandidates), threatsSoFar), pct)
					}
				}
				batchCancel()
				if end < len(grepCandidates) {
					time.Sleep(10 * time.Millisecond)
				}
			}
		}

		for _, f := range scannedFiles {
			if f.ThreatLevel != string(ThreatClean) {
				threatCount++
			}
		}
	}

	// Keep all threats in the returned list; cap clean rows at 500 so huge sites (e.g. Bitrix) don't freeze the UI.
	const maxCleanInResult = 500
	totalScannedCount := len(scannedFiles)
	cleanOmitted := 0
	if totalScannedCount > maxCleanInResult {
		filtered := make([]ScannedFile, 0, threatCount+maxCleanInResult)
		cleanKept := 0
		for _, f := range scannedFiles {
			if f.ThreatLevel != string(ThreatClean) {
				filtered = append(filtered, f)
			} else if cleanKept < maxCleanInResult {
				filtered = append(filtered, f)
				cleanKept++
			} else {
				cleanOmitted++
			}
		}
		scannedFiles = filtered
	}

	durationMs := time.Since(start).Milliseconds()
	_ = s.database.SaveFileSecurityHistory(ctx, &db.FileSecurityHistoryRecord{
		ID:          uuid.New().String(),
		ServerID:    req.ServerID,
		ScanType:    "scan",
		BasePath:    cleanPath,
		Summary:     fmt.Sprintf("files=%d, threats=%d, range=%s, types=%s", totalScannedCount, threatCount, req.TimeRange, req.FileTypes),
		ThreatCount: threatCount,
		FilesCount:  totalScannedCount,
		DurationMs:  durationMs,
	})

	return &ScanFilesResult{
		Files:        scannedFiles,
		ScannedCount: totalScannedCount,
		ThreatCount:  threatCount,
		Truncated:    truncated,
		CleanOmitted: cleanOmitted,
		DurationMs:   durationMs,
	}, nil
}

// DeleteScannedFile deletes a file after verifying path safety.
func (s *Service) DeleteScannedFile(ctx context.Context, serverID, filePath string) error {
	rawPath := strings.TrimSpace(filePath)
	if err := validateSafeFilePath(rawPath); err != nil {
		return err
	}
	cleanPath := path.Clean(rawPath)

	client, _, err := s.getSSHClient(ctx, serverID)
	if err != nil {
		return err
	}

	cmd := fmt.Sprintf("rm -f %s", ssh.ShellEscape(cleanPath))
	_, err = s.execCmd(ctx, client, cmd)
	if err != nil {
		return fmt.Errorf("не удалось удалить файл: %w", err)
	}
	return nil
}

// ReadScannedFile reads file content for viewing/editing (up to 2MB).
func (s *Service) ReadScannedFile(ctx context.Context, serverID, filePath string) (string, error) {
	cleanPath := path.Clean(strings.TrimSpace(filePath))
	if err := validateSafeFilePath(cleanPath); err != nil {
		return "", err
	}

	client, _, err := s.getSSHClient(ctx, serverID)
	if err != nil {
		return "", err
	}

	cmd := fmt.Sprintf("head -c 2097152 %s", ssh.ShellEscape(cleanPath))
	out, err := s.execCmd(ctx, client, cmd)
	if err != nil {
		return "", fmt.Errorf("не удалось прочитать файл: %w", err)
	}
	return out, nil
}

// SaveScannedFile writes modified file content back with automatic backup.
func (s *Service) SaveScannedFile(ctx context.Context, serverID, filePath, content string) error {
	cleanPath := path.Clean(strings.TrimSpace(filePath))
	if err := validateSafeFilePath(cleanPath); err != nil {
		return err
	}

	client, _, err := s.getSSHClient(ctx, serverID)
	if err != nil {
		return err
	}

	// SaveScannedFile writes modified file content back with automatic backup.
	backupCmd := fmt.Sprintf("cp -p %s %s.bak.%d 2>/dev/null || true", ssh.ShellEscape(cleanPath), ssh.ShellEscape(cleanPath), time.Now().Unix())
	_, _ = s.execCmd(ctx, client, backupCmd)

	if err := client.WriteFile(ctx, cleanPath, []byte(content), os.FileMode(0644)); err != nil {
		return fmt.Errorf("ошибка сохранения файла: %w", err)
	}
	return nil
}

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
mkdir -p -- "$QDIR"
chmod 700 -- "$QDIR"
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

func (s *Service) ListFileExclusions(ctx context.Context, serverID string) ([]FileSecurityExclusion, error) {
	records, err := s.database.ListFileSecurityExclusions(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]FileSecurityExclusion, 0, len(records))
	for _, r := range records {
		out = append(out, FileSecurityExclusion{
			ID:        r.ID,
			ServerID:  r.ServerID,
			Pattern:   r.Pattern,
			Reason:    r.Reason,
			CreatedAt: r.CreatedAt.Format("2006-01-02 15:04"),
		})
	}
	return out, nil
}

func (s *Service) AddFileExclusion(ctx context.Context, serverID, pattern, reason string) (*FileSecurityExclusion, error) {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return nil, fmt.Errorf("маска исключения не может быть пустой")
	}
	record := &db.FileSecurityExclusionRecord{
		ID:        uuid.New().String(),
		ServerID:  serverID,
		Pattern:   pattern,
		Reason:    reason,
		CreatedAt: time.Now(),
	}
	if err := s.database.SaveFileSecurityExclusion(ctx, record); err != nil {
		return nil, err
	}
	return &FileSecurityExclusion{
		ID:        record.ID,
		ServerID:  record.ServerID,
		Pattern:   record.Pattern,
		Reason:    record.Reason,
		CreatedAt: record.CreatedAt.Format("2006-01-02 15:04"),
	}, nil
}

func (s *Service) DeleteFileExclusion(ctx context.Context, exclusionID string) error {
	return s.database.DeleteFileSecurityExclusion(ctx, exclusionID)
}

func (s *Service) ListFileSignatures(ctx context.Context, serverID string) ([]FileSecuritySignature, error) {
	records, err := s.database.ListFileSecuritySignatures(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]FileSecuritySignature, 0, len(records))
	for _, r := range records {
		out = append(out, FileSecuritySignature{
			ID:          r.ID,
			ServerID:    r.ServerID,
			Name:        r.Name,
			Pattern:     r.Pattern,
			ThreatLevel: r.ThreatLevel,
			Description: r.Description,
			Enabled:     r.Enabled,
			CreatedAt:   r.CreatedAt.Format("2006-01-02 15:04"),
			UpdatedAt:   r.UpdatedAt.Format("2006-01-02 15:04"),
		})
	}
	return out, nil
}

func (s *Service) SaveFileSignature(ctx context.Context, sig FileSecuritySignature) (*FileSecuritySignature, error) {
	name := strings.TrimSpace(sig.Name)
	if name == "" {
		return nil, fmt.Errorf("название сигнатуры не может быть пустым")
	}
	pattern := strings.TrimSpace(sig.Pattern)
	if pattern == "" {
		return nil, fmt.Errorf("регулярное выражение сигнатуры не может быть пустым")
	}
	if _, err := regexp.Compile(pattern); err != nil {
		return nil, fmt.Errorf("некорректное регулярное выражение: %w", err)
	}
	threatLevel := sig.ThreatLevel
	if threatLevel != string(ThreatSuspicious) && threatLevel != string(ThreatMalicious) {
		threatLevel = string(ThreatMalicious)
	}
	id := strings.TrimSpace(sig.ID)
	if id == "" {
		id = uuid.New().String()
	}
	rec := &db.FileSecuritySignatureRecord{
		ID:          id,
		ServerID:    strings.TrimSpace(sig.ServerID),
		Name:        name,
		Pattern:     pattern,
		ThreatLevel: threatLevel,
		Description: strings.TrimSpace(sig.Description),
		Enabled:     sig.Enabled,
	}
	if err := s.database.SaveFileSecuritySignature(ctx, rec); err != nil {
		return nil, err
	}
	return &FileSecuritySignature{
		ID:          rec.ID,
		ServerID:    rec.ServerID,
		Name:        rec.Name,
		Pattern:     rec.Pattern,
		ThreatLevel: rec.ThreatLevel,
		Description: rec.Description,
		Enabled:     rec.Enabled,
		CreatedAt:   rec.CreatedAt.Format("2006-01-02 15:04"),
		UpdatedAt:   rec.UpdatedAt.Format("2006-01-02 15:04"),
	}, nil
}

func (s *Service) DeleteFileSignature(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("ID сигнатуры не может быть пустым")
	}
	return s.database.DeleteFileSecuritySignature(ctx, id)
}

func (s *Service) ToggleFileSignature(ctx context.Context, id string, enabled bool) error {
	if strings.TrimSpace(id) == "" {
		return fmt.Errorf("ID сигнатуры не может быть пустым")
	}
	return s.database.ToggleFileSecuritySignature(ctx, id, enabled)
}

func (s *Service) CreateFileSnapshot(ctx context.Context, serverID, siteID, name, basePath string) (*FileSecuritySnapshot, error) {
	cleanPath := path.Clean(strings.TrimSpace(basePath))
	if cleanPath == "" || cleanPath == "." || !strings.HasPrefix(cleanPath, "/") || cleanPath == "/" {
		return nil, fmt.Errorf("укажите корректный каталог для создания снимка (например, /var/www/site)")
	}
	if name == "" {
		name = fmt.Sprintf("Снимок %s (%s)", path.Base(cleanPath), time.Now().Format("02.01 15:04"))
	}

	client, _, err := s.getSSHClient(ctx, serverID)
	if err != nil {
		return nil, err
	}

	// Fetch exclusions for this server to prune heavy non-code assets.
	exclusions, _ := s.database.ListFileSecurityExclusions(ctx, serverID)
	var exList []string
	for _, ex := range exclusions {
		pat := strings.TrimSpace(ex.Pattern)
		if pat != "" {
			exList = append(exList, pat)
		}
	}
	exJSON, _ := json.Marshal(exList)

	// High-speed streaming manifest generator with Python 3 (single-process) and GNU find fallback.
	script := fmt.Sprintf(`
TARGET=%s
EX_JSON=%s
if [ ! -d "$TARGET" ]; then
  echo "DIR_NOT_FOUND"
  exit 2
fi
if command -v python3 >/dev/null 2>&1; then
  python3 -c "
import os, sys, hashlib, stat, json, fnmatch

base = sys.argv[1]
try:
    ex_list = [x.strip() for x in json.loads(sys.argv[2]) if x.strip()]
except Exception:
    ex_list = []

prune_dirs = {'.git', 'node_modules', 'vendor', 'cache', '.svn', '.hg', 'sessions', 'tmp'}

for root, dirs, files in os.walk(base, topdown=True):
    new_dirs = []
    for d in dirs:
        if d in prune_dirs:
            continue
        full_d = os.path.join(root, d)
        rel_d = os.path.relpath(full_d, base).replace('\\\\', '/')
        if any(ex in full_d or ex == rel_d or ex == d or fnmatch.fnmatch(full_d, ex) or fnmatch.fnmatch(d, ex) for ex in ex_list):
            continue
        new_dirs.append(d)
    dirs[:] = new_dirs

    for f in files:
        full_f = os.path.join(root, f)
        rel_f = os.path.relpath(full_f, base).replace('\\\\', '/')
        if any(ex in full_f or ex == rel_f or ex == f or fnmatch.fnmatch(full_f, ex) or fnmatch.fnmatch(f, ex) for ex in ex_list):
            continue
        try:
            st = os.stat(full_f)
            if not stat.S_ISREG(st.st_mode):
                continue
            sz = st.st_size
            mt = int(st.st_mtime)
            h = hashlib.sha256()
            if sz > 15 * 1024 * 1024:
                with open(full_f, 'rb') as fp:
                    h.update(fp.read(65536))
                h.update(f'{sz}_{mt}'.encode())
            else:
                with open(full_f, 'rb') as fp:
                    while True:
                        buf = fp.read(65536)
                        if not buf:
                            break
                        h.update(buf)
            print(f'{rel_f}\t{sz}\t{mt}\t{h.hexdigest()}')
        except Exception:
            continue
" "$TARGET" "$EX_JSON"
else
  cd "$TARGET" || exit 1
  find . -xdev \( -path './vendor*' -prune -o -path './node_modules*' -prune -o -path './.git*' -prune -o -path './cache*' -prune \) -o -type f -size -15M -exec sha256sum {} + 2>/dev/null | while read -r h f; do
    rel=${f#./}
    sz=$(stat -c %%s "$f" 2>/dev/null || echo 0)
    mt=$(stat -c %%Y "$f" 2>/dev/null || echo 0)
    printf '%%s\t%%s\t%%s\t%%s\n' "$rel" "$sz" "$mt" "$h"
  done
fi
`, ssh.ShellEscape(cleanPath), ssh.ShellEscape(string(exJSON)))

	out, err := s.execCmd(ctx, client, script)
	if err != nil {
		return nil, fmt.Errorf("не удалось создать снимок файлов: %w", err)
	}

	entries := make([]SnapshotManifestEntry, 0)
	var totalSize int64
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line == "DIR_NOT_FOUND" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 4 {
			continue
		}
		sz, _ := strconv.ParseInt(parts[1], 10, 64)
		mt, _ := strconv.ParseInt(parts[2], 10, 64)
		entries = append(entries, SnapshotManifestEntry{
			Path:   parts[0],
			Size:   sz,
			Mtime:  mt,
			SHA256: parts[3],
		})
		totalSize += sz
	}

	manifestBytes, err := json.Marshal(entries)
	if err != nil {
		return nil, fmt.Errorf("ошибка сериализации манифеста: %w", err)
	}

	record := &db.FileSecuritySnapshotRecord{
		ID:             uuid.New().String(),
		ServerID:       serverID,
		SiteID:         siteID,
		Name:           name,
		BasePath:       cleanPath,
		FilesCount:     len(entries),
		TotalSizeBytes: totalSize,
		ManifestJSON:   string(manifestBytes),
		CreatedAt:      time.Now(),
	}

	if err := s.database.SaveFileSecuritySnapshot(ctx, record); err != nil {
		return nil, err
	}

	return &FileSecuritySnapshot{
		ID:             record.ID,
		ServerID:       record.ServerID,
		SiteID:         record.SiteID,
		Name:           record.Name,
		BasePath:       record.BasePath,
		FilesCount:     record.FilesCount,
		TotalSizeBytes: record.TotalSizeBytes,
		CreatedAt:      record.CreatedAt.Format("2006-01-02 15:04"),
	}, nil
}

func (s *Service) ListFileSnapshots(ctx context.Context, serverID string) ([]FileSecuritySnapshot, error) {
	records, err := s.database.ListFileSecuritySnapshots(ctx, serverID)
	if err != nil {
		return nil, err
	}
	out := make([]FileSecuritySnapshot, 0, len(records))
	for _, r := range records {
		out = append(out, FileSecuritySnapshot{
			ID:             r.ID,
			ServerID:       r.ServerID,
			SiteID:         r.SiteID,
			Name:           r.Name,
			BasePath:       r.BasePath,
			FilesCount:     r.FilesCount,
			TotalSizeBytes: r.TotalSizeBytes,
			CreatedAt:      r.CreatedAt.Format("2006-01-02 15:04"),
		})
	}
	return out, nil
}

func (s *Service) DeleteFileSnapshot(ctx context.Context, snapshotID string) error {
	return s.database.DeleteFileSecuritySnapshot(ctx, snapshotID)
}

func (s *Service) CompareWithSnapshot(ctx context.Context, snapshotID string) (*SnapshotDiffResult, error) {
	start := time.Now()
	snapshot, err := s.database.GetFileSecuritySnapshot(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	if snapshot == nil {
		return nil, fmt.Errorf("снимок не найден")
	}

	var baseEntries []SnapshotManifestEntry
	if err := json.Unmarshal([]byte(snapshot.ManifestJSON), &baseEntries); err != nil {
		return nil, fmt.Errorf("ошибка чтения манифеста базового снимка: %w", err)
	}

	baseMap := make(map[string]SnapshotManifestEntry)
	for _, e := range baseEntries {
		baseMap[e.Path] = e
	}

	client, _, err := s.getSSHClient(ctx, snapshot.ServerID)
	if err != nil {
		return nil, err
	}

	exclusions, _ := s.database.ListFileSecurityExclusions(ctx, snapshot.ServerID)
	var exList []string
	for _, ex := range exclusions {
		pat := strings.TrimSpace(ex.Pattern)
		if pat != "" {
			exList = append(exList, pat)
		}
	}
	exJSON, _ := json.Marshal(exList)

	// High-speed current state capture with Python 3 and fallback.
	script := fmt.Sprintf(`
TARGET=%s
EX_JSON=%s
if [ ! -d "$TARGET" ]; then
  echo "DIR_NOT_FOUND"
  exit 2
fi
if command -v python3 >/dev/null 2>&1; then
  python3 -c "
import os, sys, hashlib, stat, pwd, grp, json, fnmatch

base = sys.argv[1]
try:
    ex_list = [x.strip() for x in json.loads(sys.argv[2]) if x.strip()]
except Exception:
    ex_list = []

prune_dirs = {'.git', 'node_modules', 'vendor', 'cache', '.svn', '.hg', 'sessions', 'tmp'}

for root, dirs, files in os.walk(base, topdown=True):
    new_dirs = []
    for d in dirs:
        if d in prune_dirs:
            continue
        full_d = os.path.join(root, d)
        rel_d = os.path.relpath(full_d, base).replace('\\\\', '/')
        if any(ex in full_d or ex == rel_d or ex == d or fnmatch.fnmatch(full_d, ex) or fnmatch.fnmatch(d, ex) for ex in ex_list):
            continue
        new_dirs.append(d)
    dirs[:] = new_dirs

    for f in files:
        full_f = os.path.join(root, f)
        rel_f = os.path.relpath(full_f, base).replace('\\\\', '/')
        if any(ex in full_f or ex == rel_f or ex == f or fnmatch.fnmatch(full_f, ex) or fnmatch.fnmatch(f, ex) for ex in ex_list):
            continue
        try:
            st = os.stat(full_f)
            if not stat.S_ISREG(st.st_mode):
                continue
            sz = st.st_size
            mt = int(st.st_mtime)
            perm = oct(stat.S_IMODE(st.st_mode))[-4:]
            try:
                own = f'{pwd.getpwuid(st.st_uid).pw_name}:{grp.getgrgid(st.st_gid).gr_name}'
            except Exception:
                own = f'{st.st_uid}:{st.st_gid}'
            h = hashlib.sha256()
            if sz > 15 * 1024 * 1024:
                with open(full_f, 'rb') as fp:
                    h.update(fp.read(65536))
                h.update(f'{sz}_{mt}'.encode())
            else:
                with open(full_f, 'rb') as fp:
                    while True:
                        buf = fp.read(65536)
                        if not buf:
                            break
                        h.update(buf)
            print(f'{rel_f}\t{sz}\t{perm}\t{own}\t{mt}\t{h.hexdigest()}')
        except Exception:
            continue
" "$TARGET" "$EX_JSON"
else
  cd "$TARGET" || exit 1
  find . -xdev \( -path './vendor*' -prune -o -path './node_modules*' -prune -o -path './.git*' -prune -o -path './cache*' -prune \) -o -type f -size -15M -exec sha256sum {} + 2>/dev/null | while read -r h f; do
    rel=${f#./}
    sz=$(stat -c %%s "$f" 2>/dev/null || echo 0)
    perm=$(stat -c %%a "$f" 2>/dev/null || echo 0644)
    own=$(stat -c '%%U:%%G' "$f" 2>/dev/null || echo root:root)
    mt=$(stat -c %%Y "$f" 2>/dev/null || echo 0)
    printf '%%s\t%%s\t%%s\t%%s\t%%s\t%%s\n' "$rel" "$sz" "$perm" "$own" "$mt" "$h"
  done
fi
`, ssh.ShellEscape(snapshot.BasePath), ssh.ShellEscape(string(exJSON)))

	out, err := s.execCmd(ctx, client, script)
	if err != nil {
		return nil, fmt.Errorf("не удалось получить текущее состояние каталога: %w", err)
	}

	currentSeen := make(map[string]bool)
	addedFiles := make([]ScannedFile, 0)
	modifiedFiles := make([]ScannedFile, 0)
	deletedFiles := make([]string, 0)

	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || line == "DIR_NOT_FOUND" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 6 {
			continue
		}
		relPath := parts[0]
		sz, _ := strconv.ParseInt(parts[1], 10, 64)
		perm := parts[2]
		owner := parts[3]
		mtUnix, _ := strconv.ParseInt(parts[4], 10, 64)
		currentHash := parts[5]

		currentSeen[relPath] = true
		fullPath := path.Join(snapshot.BasePath, relPath)
		modTimeStr := time.Unix(mtUnix, 0).Format("2006-01-02 15:04:05")

		baseEntry, existsInBase := baseMap[relPath]
		if !existsInBase {
			f := ScannedFile{
				Path:          fullPath,
				Size:          sz,
				FormattedSize: formatByteSize(sz),
				ModTime:       modTimeStr,
				Permissions:   perm,
				Owner:         owner,
				ThreatLevel:   string(ThreatClean),
				Reasons:       []string{"Новый файл (отсутствовал в эталонном снимке)"},
			}
			addedFiles = append(addedFiles, f)
		} else if baseEntry.SHA256 != currentHash || baseEntry.Size != sz {
			f := ScannedFile{
				Path:          fullPath,
				Size:          sz,
				FormattedSize: formatByteSize(sz),
				ModTime:       modTimeStr,
				Permissions:   perm,
				Owner:         owner,
				ThreatLevel:   string(ThreatClean),
				Reasons:       []string{"Содержимое файла изменено с момента снимка"},
			}
			modifiedFiles = append(modifiedFiles, f)
		}
	}

	for baseRel := range baseMap {
		if !currentSeen[baseRel] {
			deletedFiles = append(deletedFiles, path.Join(snapshot.BasePath, baseRel))
		}
	}

	// Run quick malware analysis on Added and Modified files.
	changedFiles := append(addedFiles, modifiedFiles...)
	if len(changedFiles) > 0 {
		var grepPaths []string
		pathMap := make(map[string]*ScannedFile)

		for i := range addedFiles {
			f := &addedFiles[i]
			ext := strings.ToLower(path.Ext(f.Path))
			if dangerousScriptExtensions[ext] || isUnderUploadDir(f.Path) {
				f.ThreatLevel = string(ThreatSuspicious)
				f.Reasons = appendUnique(f.Reasons, "Новый скрипт добавлен после фиксации базового снимка")
			}
			grepPaths = append(grepPaths, f.Path)
			pathMap[f.Path] = f
		}
		for i := range modifiedFiles {
			f := &modifiedFiles[i]
			ext := strings.ToLower(path.Ext(f.Path))
			if dangerousScriptExtensions[ext] {
				f.ThreatLevel = string(ThreatSuspicious)
			}
			grepPaths = append(grepPaths, f.Path)
			pathMap[f.Path] = f
		}

		var activeCustomSignatures []*db.FileSecuritySignatureRecord
		if dbSigs, err := s.database.ListFileSecuritySignatures(ctx, snapshot.ServerID); err == nil {
			for _, cs := range dbSigs {
				if cs.Enabled && strings.TrimSpace(cs.Pattern) != "" {
					activeCustomSignatures = append(activeCustomSignatures, cs)
				}
			}
		}

		if len(grepPaths) > 0 {
			const batchSize = 100
			for i := 0; i < len(grepPaths); i += batchSize {
				end := i + batchSize
				if end > len(grepPaths) {
					end = len(grepPaths)
				}
				batch := grepPaths[i:end]
				escapedPaths := make([]string, len(batch))
				for idx, p := range batch {
					escapedPaths[idx] = ssh.ShellEscape(p)
				}
				grepCmd := fmt.Sprintf(
					"grep -i -E -n -H -m 2 %s %s 2>/dev/null",
					ssh.ShellEscape(webshellRegexPattern),
					strings.Join(escapedPaths, " "),
				)
				grepOut, _ := s.execCmd(ctx, client, grepCmd)
				if grepOut != "" {
					gScanner := newLineScanner(grepOut)
					for gScanner.Scan() {
						parts := strings.SplitN(gScanner.Text(), ":", 3)
						if len(parts) >= 3 {
							matchedPath := parts[0]
							lineNum := parts[1]
							snippet := strings.TrimSpace(parts[2])
							if len(snippet) > 160 {
								snippet = snippet[:160] + "..."
							}
							if f, ok := pathMap[matchedPath]; ok {
								f.ThreatLevel = string(ThreatMalicious)
								f.Reasons = appendUnique(f.Reasons, fmt.Sprintf("Обнаружена вредоносная сигнатура (строка %s)", lineNum))
								if f.Snippet == "" {
									f.Snippet = snippet
								}
							}
						}
					}
				}

				for _, cs := range activeCustomSignatures {
					csGrepCmd := fmt.Sprintf(
						"grep -i -E -n -H -m 2 %s %s 2>/dev/null",
						ssh.ShellEscape(cs.Pattern),
						strings.Join(escapedPaths, " "),
					)
					csOut, _ := s.execCmd(ctx, client, csGrepCmd)
					if csOut != "" {
						csScanner := newLineScanner(csOut)
						for csScanner.Scan() {
							parts := strings.SplitN(csScanner.Text(), ":", 3)
							if len(parts) >= 3 {
								matchedPath := parts[0]
								lineNum := parts[1]
								snippet := strings.TrimSpace(parts[2])
								if len(snippet) > 160 {
									snippet = snippet[:160] + "..."
								}
								if f, ok := pathMap[matchedPath]; ok {
									if cs.ThreatLevel == string(ThreatMalicious) {
										f.ThreatLevel = string(ThreatMalicious)
									} else if f.ThreatLevel != string(ThreatMalicious) {
										f.ThreatLevel = string(ThreatSuspicious)
									}
									f.Reasons = appendUnique(f.Reasons, fmt.Sprintf("Сигнатура \"%s\" (строка %s)", cs.Name, lineNum))
									if f.Snippet == "" {
										f.Snippet = snippet
									}
								}
							}
						}
					}
				}
			}
		}
	}

	durationMs := time.Since(start).Milliseconds()
	diffThreats := 0
	for _, f := range addedFiles {
		if f.ThreatLevel != string(ThreatClean) {
			diffThreats++
		}
	}
	for _, f := range modifiedFiles {
		if f.ThreatLevel != string(ThreatClean) {
			diffThreats++
		}
	}
	_ = s.database.SaveFileSecurityHistory(ctx, &db.FileSecurityHistoryRecord{
		ID:          uuid.New().String(),
		ServerID:    snapshot.ServerID,
		ScanType:    "snapshot_diff",
		BasePath:    snapshot.BasePath,
		Summary:     fmt.Sprintf("snapshot=%s, +%d, ~%d, -%d, threats=%d", snapshot.Name, len(addedFiles), len(modifiedFiles), len(deletedFiles), diffThreats),
		ThreatCount: diffThreats,
		FilesCount:  len(addedFiles) + len(modifiedFiles) + len(deletedFiles),
		DurationMs:  durationMs,
	})

	return &SnapshotDiffResult{
		SnapshotID:    snapshot.ID,
		SnapshotName:  snapshot.Name,
		BasePath:      snapshot.BasePath,
		AddedFiles:    addedFiles,
		ModifiedFiles: modifiedFiles,
		DeletedFiles:  deletedFiles,
		TotalAdded:    len(addedFiles),
		TotalModified: len(modifiedFiles),
		TotalDeleted:  len(deletedFiles),
		DurationMs:    durationMs,
	}, nil
}

func validateSafeFilePath(p string) error {
	if p == "" || p == "." || !path.IsAbs(p) || strings.ContainsAny(p, "\r\n\x00\\") || path.Clean(p) != p {
		return fmt.Errorf("недопустимый путь к файлу")
	}
	for _, segment := range strings.Split(p, "/") {
		if segment == ".." || segment == "." {
			return fmt.Errorf("недопустимый путь к файлу")
		}
	}
	forbidden := []string{
		"/", "/etc", "/bin", "/sbin", "/usr", "/boot",
		"/lib", "/lib64", "/sys", "/proc", "/dev", "/root",
		"/var/lib", "/var/log", "/var/run", "/var/spool", "/var/cache", "/var/tmp",
	}
	for _, f := range forbidden {
		// The root entry must match only the root itself. Trimming its slash
		// would otherwise turn the prefix into an empty string and reject
		// every absolute path, including ordinary website files.
		if f == "/" {
			if p == "/" {
				return fmt.Errorf("операции над системным каталогом '%s' заблокированы", p)
			}
			continue
		}
		if p == f || strings.HasPrefix(p, strings.TrimRight(f, "/")+"/") {
			return fmt.Errorf("операции над системным каталогом '%s' заблокированы", p)
		}
	}
	return nil
}

func isUnderUploadDir(p string) bool {
	low := strings.ToLower(p)
	for _, dir := range uploadDirNames {
		if strings.Contains(low, "/"+dir+"/") || strings.HasSuffix(low, "/"+dir) {
			return true
		}
	}
	return false
}

func isPathExcluded(filePath string, exclusions []*db.FileSecurityExclusionRecord) bool {
	// Scanned paths are always POSIX-style, so matching must not depend on the
	// host OS separator (filepath.Match on Windows lets "*" cross "/").
	for _, exc := range exclusions {
		pattern := strings.TrimSpace(exc.Pattern)
		if pattern == "" {
			continue
		}
		if filePath == pattern {
			return true
		}
		if !strings.ContainsAny(pattern, "*?[") {
			cleanPattern := strings.TrimSuffix(pattern, "/")
			if filePath == cleanPattern ||
				strings.HasPrefix(filePath, cleanPattern+"/") ||
				strings.Contains(filePath, "/"+strings.Trim(cleanPattern, "/")+"/") ||
				strings.HasSuffix(filePath, "/"+cleanPattern) ||
				strings.Contains(filePath, pattern) {
				return true
			}
			continue
		}
		if strings.HasSuffix(pattern, "/*") {
			dir := strings.TrimSuffix(pattern, "/*")
			if filePath == dir || strings.HasPrefix(filePath, dir+"/") {
				return true
			}
			cleanDir := strings.Trim(dir, "/")
			if strings.Contains(filePath, "/"+cleanDir+"/") || strings.HasSuffix(filePath, "/"+cleanDir) {
				return true
			}
		}
		if strings.HasPrefix(pattern, "*/") && strings.HasSuffix(pattern, "/*") {
			mid := strings.TrimSuffix(strings.TrimPrefix(pattern, "*/"), "/*")
			if strings.Contains(filePath, "/"+mid+"/") || strings.HasSuffix(filePath, "/"+mid) {
				return true
			}
		}
		if strings.HasPrefix(pattern, "*.") && !strings.Contains(pattern[2:], "/") {
			if strings.HasSuffix(filePath, pattern[1:]) {
				return true
			}
		}
		if matched, _ := path.Match(pattern, filePath); matched {
			return true
		}
		segments := strings.Split(strings.Trim(filePath, "/"), "/")
		for i := range segments {
			if matched, _ := path.Match(pattern, strings.Join(segments[i:], "/")); matched {
				return true
			}
		}
	}
	return false
}

func formatByteSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func newLineScanner(input string) *bufio.Scanner {
	sc := bufio.NewScanner(strings.NewReader(input))
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	return sc
}

func appendUnique(slice []string, val string) []string {
	for _, item := range slice {
		if item == val {
			return slice
		}
	}
	return append(slice, val)
}

// --- Background Task Wrappers (Pause / Resume / Cancel) ---

func (s *Service) StartFileScanTask(ctx context.Context, req ScanFilesRequest) (*db.TaskRecord, error) {
	if s.engine == nil {
		return nil, fmt.Errorf("движок задач не инициализирован")
	}
	payload, _ := json.Marshal(req)
	title := fmt.Sprintf("Сканирование файлов: %s", path.Clean(strings.TrimSpace(req.BasePath)))
	return s.engine.Submit(req.ServerID, "security_file_scan", title, string(payload))
}

func (s *Service) handleFileScanTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	var req ScanFilesRequest
	if err := json.Unmarshal([]byte(task.Payload), &req); err != nil {
		return "", fmt.Errorf("ошибка разбора параметров сканирования: %w", err)
	}
	logger.SetStep("Поиск файлов на сервере...", 5)
	res, err := s.scanFilesInternal(ctx, req, nil, logger)
	if err != nil {
		return "", err
	}
	logger.SetStep("Формирование отчёта...", 98)
	out, err := json.Marshal(res)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func (s *Service) StartCreateSnapshotTask(ctx context.Context, serverID, siteID, name, basePath string) (*db.TaskRecord, error) {
	if s.engine == nil {
		return nil, fmt.Errorf("движок задач не инициализирован")
	}
	payload, _ := json.Marshal(map[string]string{
		"server_id": serverID,
		"site_id":   siteID,
		"name":      name,
		"base_path": basePath,
	})
	title := fmt.Sprintf("Создание снимка: %s", path.Clean(strings.TrimSpace(basePath)))
	return s.engine.Submit(serverID, "security_snapshot_create", title, string(payload))
}

func (s *Service) handleCreateSnapshotTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	var p struct {
		ServerID string `json:"server_id"`
		SiteID   string `json:"site_id"`
		Name     string `json:"name"`
		BasePath string `json:"base_path"`
	}
	if err := json.Unmarshal([]byte(task.Payload), &p); err != nil {
		return "", err
	}
	if err := logger.WaitIfPaused(ctx); err != nil {
		return "", err
	}
	logger.SetStep("Индексация файлов и расчёт SHA-256...", 25)
	snap, err := s.CreateFileSnapshot(ctx, p.ServerID, p.SiteID, p.Name, p.BasePath)
	if err != nil {
		return "", err
	}
	out, _ := json.Marshal(snap)
	return string(out), nil
}

func (s *Service) StartCompareSnapshotTask(ctx context.Context, snapshotID string) (*db.TaskRecord, error) {
	if s.engine == nil {
		return nil, fmt.Errorf("движок задач не инициализирован")
	}
	snap, err := s.database.GetFileSecuritySnapshot(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	if snap == nil {
		return nil, fmt.Errorf("снимок не найден")
	}
	payload, _ := json.Marshal(map[string]string{
		"snapshot_id": snapshotID,
	})
	title := fmt.Sprintf("Сравнение со снимком: %s", snap.Name)
	return s.engine.Submit(snap.ServerID, "security_snapshot_diff", title, string(payload))
}

func (s *Service) handleCompareSnapshotTask(ctx context.Context, task *db.TaskRecord, logger tasks.TaskLogger) (string, error) {
	var p struct {
		SnapshotID string `json:"snapshot_id"`
	}
	if err := json.Unmarshal([]byte(task.Payload), &p); err != nil {
		return "", err
	}
	if err := logger.WaitIfPaused(ctx); err != nil {
		return "", err
	}
	logger.SetStep("Сверка файлов с эталоном...", 25)
	diff, err := s.CompareWithSnapshot(ctx, p.SnapshotID)
	if err != nil {
		return "", err
	}
	out, _ := json.Marshal(diff)
	return string(out), nil
}
