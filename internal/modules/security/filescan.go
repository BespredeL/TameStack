package security

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"tamestack/internal/db"
	"tamestack/internal/ssh"
	"tamestack/internal/tasks"
)

var webshellRegexPattern = `eval\s*\(.*(base64_decode|gzinflate|str_rot13|gzuncompress|bzdecompress|hex2bin)|assert\s*\(\s*\$_(POST|GET|REQUEST|COOKIE)|(system|shell_exec|exec|passthru|popen|proc_open|call_user_func|call_user_func_array|create_function)\s*\(.*\$_(POST|GET|REQUEST|COOKIE)|\$_POST\[.+\]\s*\(\s*\$_POST|(c99shell|r57shell|WSO_VERSION|FilesMan|ALFA_DATA|Mini\s*Shell|b374k)|(preg_replace|mb_ereg_replace)\s*\(\s*['"].*/e['"]|(auto_prepend_file|auto_append_file)\s*=`

const findPruneExpr = `\( -name vendor -o -name node_modules -o -name .git -o -name cache \) -prune`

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
(nice -n 19 find "$TARGET" -xdev `+findPruneExpr+` -o -type f %s %s -size -10M -printf '%%p\t%%s\t%%m\t%%u:%%g\t%%Ts\n' 2>/dev/null || nice -n 19 find "$TARGET" -xdev `+findPruneExpr+` -o -type f %s %s -size -10M -exec stat -c '%%n\t%%s\t%%a\t%%U:%%G\t%%Y' {} + 2>/dev/null)%s`,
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
					"nice -n 19 grep -i -E -n -H -m 2 -- %s %s 2>/dev/null",
					ssh.ShellEscape(webshellRegexPattern),
					strings.Join(escapedPaths, " "),
				)

				grepOut, _ := s.execCmd(batchCtx, client, grepCmd)
				if grepOut != "" {
					gScanner := newLineScanner(grepOut)
					for gScanner.Scan() {
						gLine := gScanner.Text()
						matchedPath, lineNum, snippet, ok := parseGrepHit(gLine)
						if ok {
							snippet = strings.TrimSpace(snippet)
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
						"grep -i -E -n -H -m 2 -- %s %s 2>/dev/null",
						ssh.ShellEscape(cs.Pattern),
						strings.Join(escapedPaths, " "),
					)
					csOut, _ := s.execCmd(ctx, client, csGrepCmd)
					if csOut != "" {
						csScanner := newLineScanner(csOut)
						for csScanner.Scan() {
							csLine := csScanner.Text()
							matchedPath, lineNum, snippet, ok := parseGrepHit(csLine)
							if ok {
								snippet = strings.TrimSpace(snippet)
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
							matchedPath, lineNum, ok := parsePathLineSuffix(strings.TrimSpace(line))
							if ok {
								if f, ok := candidatesMap[matchedPath]; ok {
									if f.ThreatLevel == string(ThreatClean) {
										f.ThreatLevel = string(ThreatSuspicious)
									}
									f.Reasons = appendUnique(f.Reasons, fmt.Sprintf("Аномально длинная строка (>4000 символов, строка %s)", lineNum))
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

// parseGrepHit splits grep -H -n output. The path may itself contain colons,
// so the line number is the first :<digits>: group rather than the first colon.
func parseGrepHit(line string) (matchedPath, lineNum, snippet string, ok bool) {
	for i := 0; i < len(line); i++ {
		if line[i] != ':' {
			continue
		}
		j := i + 1
		for j < len(line) && line[j] >= '0' && line[j] <= '9' {
			j++
		}
		if j > i+1 && j < len(line) && line[j] == ':' {
			return line[:i], line[i+1 : j], line[j+1:], true
		}
	}
	return "", "", "", false
}

func parsePathLineSuffix(line string) (matchedPath, lineNum string, ok bool) {
	idx := strings.LastIndex(line, ":")
	if idx <= 0 || idx == len(line)-1 {
		return "", "", false
	}
	lineNum = line[idx+1:]
	for _, ch := range lineNum {
		if ch < '0' || ch > '9' {
			return "", "", false
		}
	}
	return line[:idx], lineNum, true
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

