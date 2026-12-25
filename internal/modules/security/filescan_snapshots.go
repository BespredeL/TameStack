package security

import (
	"bufio"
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

	"github.com/google/uuid"
)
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


