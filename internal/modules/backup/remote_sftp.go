package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"

	"tamestack/internal/ssh"
)

// RemoteTransferRequest defines parameters for copying an existing backup archive
// from one managed server to another over SFTP.
type RemoteTransferRequest struct {
	SourceServerID string `json:"source_server_id"`
	TargetServerID string `json:"target_server_id"`
	BackupID       string `json:"backup_id"`
	TargetDir      string `json:"target_dir"`
}

// RemoteTransferResult reports the remote archive path, size, and SHA-256 digest.
type RemoteTransferResult struct {
	TargetServerID string `json:"target_server_id"`
	TargetPath     string `json:"target_path"`
	SizeBytes      int64  `json:"size_bytes"`
	SHA256         string `json:"sha256"`
}

// TransferBackupSFTP streams a backup archive from the source server to the target
// server over verified SFTP connections, computing its SHA-256 hash on the fly.
func (s *Service) TransferBackupSFTP(ctx context.Context, req RemoteTransferRequest) (*RemoteTransferResult, error) {
	if req.SourceServerID == "" || req.TargetServerID == "" {
		return nil, fmt.Errorf("необходимо указать исходный и целевой серверы")
	}
	if req.SourceServerID == req.TargetServerID {
		return nil, fmt.Errorf("исходный и целевой серверы должны различаться")
	}
	if req.TargetDir == "" {
		req.TargetDir = "/var/backups/tamestack"
	}
	if err := ssh.ValidateRemotePath(req.TargetDir, false); err != nil {
		return nil, fmt.Errorf("недопустимый целевой каталог: %w", err)
	}

	b, err := s.Database.GetBackup(ctx, req.BackupID)
	if err != nil {
		return nil, fmt.Errorf("бэкап не найден: %w", err)
	}
	if b.FilePath == "" {
		return nil, fmt.Errorf("у бэкапа не указан путь к файлу")
	}
	if err := ssh.ValidateRemotePath(b.FilePath, false); err != nil {
		return nil, fmt.Errorf("недопустимый путь к архиву: %w", err)
	}

	srcClient, _, err := s.GetSSHClient(ctx, req.SourceServerID)
	if err != nil {
		return nil, fmt.Errorf("ошибка подключения к исходному серверу: %w", err)
	}
	dstClient, _, err := s.GetSSHClient(ctx, req.TargetServerID)
	if err != nil {
		return nil, fmt.Errorf("ошибка подключения к целевому серверу: %w", err)
	}

	srcSFTP, err := srcClient.GetSFTP()
	if err != nil {
		return nil, fmt.Errorf("ошибка SFTP на исходном сервере: %w", err)
	}
	dstSFTP, err := dstClient.GetSFTP()
	if err != nil {
		return nil, fmt.Errorf("ошибка SFTP на целевом серверe: %w", err)
	}

	if err := dstSFTP.MkdirAll(req.TargetDir); err != nil {
		return nil, fmt.Errorf("не удалось создать каталог %s на целевом сервере: %w", req.TargetDir, err)
	}

	stageFile, cleanupStage, err := stagePrivateBackupCopy(ctx, srcClient, b.FilePath)
	if err != nil {
		return nil, err
	}
	defer cleanupStage()

	srcFile, err := srcSFTP.Open(stageFile)
	if err != nil {
		return nil, fmt.Errorf("не удалось открыть файл бэкапа %s: %w", b.FilePath, err)
	}
	defer srcFile.Close()

	baseName := path.Base(b.FilePath)
	dstPath := path.Join(req.TargetDir, baseName)
	tmpPath := dstPath + ".partial"

	dstFile, err := dstSFTP.Create(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("не удалось создать файл %s на целевом сервере: %w", tmpPath, err)
	}

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(dstFile, hasher), srcFile)
	closeErr := dstFile.Close()
	if copyErr != nil || closeErr != nil {
		_ = dstSFTP.Remove(tmpPath)
		if copyErr != nil {
			return nil, fmt.Errorf("ошибка передачи архива по SFTP: %w", copyErr)
		}
		return nil, fmt.Errorf("ошибка закрытия целевого файла: %w", closeErr)
	}

	_ = dstSFTP.Remove(dstPath)
	if err := dstSFTP.Rename(tmpPath, dstPath); err != nil {
		_ = dstSFTP.Remove(tmpPath)
		return nil, fmt.Errorf("ошибка финализации файла %s: %w", dstPath, err)
	}

	return &RemoteTransferResult{
		TargetServerID: req.TargetServerID,
		TargetPath:     dstPath,
		SizeBytes:      written,
		SHA256:         hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}
