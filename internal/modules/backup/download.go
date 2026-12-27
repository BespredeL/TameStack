package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tamestack/internal/ssh"
)

// DownloadProgressReporter receives progress updates during SFTP download.
type DownloadProgressReporter func(transferred, total int64)

// stagePrivateBackupCopy copies a root-owned archive into a directory the SSH user can read over SFTP.
func stagePrivateBackupCopy(ctx context.Context, client *ssh.SSHClient, remotePath string) (stageFile string, cleanup func(), err error) {
	if err := ssh.ValidateRemotePath(remotePath, false); err != nil {
		return "", nil, err
	}
	escapedRemote := ssh.ShellEscape(remotePath)

	stageOut, stageStderr, stageCode, stageErr := client.NewCommand("umask 077; mktemp -d \"$HOME/.tamestack-download.XXXXXX\"").Exec(ctx)
	if stageErr != nil || stageCode != 0 {
		return "", nil, fmt.Errorf("failed to create private download staging directory: %s %v", strings.TrimSpace(string(stageStderr)), stageErr)
	}
	stageDir := strings.TrimSpace(string(stageOut))
	if err := ssh.ValidateRemotePath(stageDir, true); err != nil {
		return "", nil, fmt.Errorf("invalid private download staging path: %w", err)
	}
	if !strings.HasPrefix(path.Base(stageDir), ".tamestack-download.") {
		return "", nil, fmt.Errorf("unexpected private staging directory name")
	}
	stageFile = path.Join(stageDir, path.Base(remotePath))
	escapedStageDir := ssh.ShellEscape(stageDir)
	escapedStageFile := ssh.ShellEscape(stageFile)
	cleanup = func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_, _, _, _ = client.NewCommand("rm -rf -- "+escapedStageDir).WithSudo().Exec(cleanupCtx)
	}

	stageCmd := fmt.Sprintf("set -eu; cp -- %s %s; chown -- \"$(stat -c '%%u:%%g' %s)\" %s; chmod 600 %s",
		escapedRemote, escapedStageFile, escapedStageDir, escapedStageFile, escapedStageFile)
	if _, stageErrOut, stageExit, stageExecErr := client.NewCommand(stageCmd).WithSudo().Exec(ctx); stageExecErr != nil || stageExit != 0 {
		cleanup()
		return "", nil, fmt.Errorf("failed to stage private backup copy: %s %v", strings.TrimSpace(string(stageErrOut)), stageExecErr)
	}
	return stageFile, cleanup, nil
}

// DownloadArchiveFromRemote streams an archive from the remote server via SFTP to a local file.
func DownloadArchiveFromRemote(ctx context.Context, client *ssh.SSHClient, remotePath, localDestPath string, progress DownloadProgressReporter) (string, error) {
	// Never make a database/configuration backup world-readable just to let
	// SFTP download it. Copy it into a private directory owned by the SSH user.
	stageFile, cleanupStage, err := stagePrivateBackupCopy(ctx, client, remotePath)
	if err != nil {
		return "", err
	}
	defer cleanupStage()
	escapedStageFile := ssh.ShellEscape(stageFile)

	sizeCmd := fmt.Sprintf("stat -c %%s %s 2>/dev/null", escapedStageFile)
	outSize, _, _, err := client.NewCommand(sizeCmd).WithSudo().Exec(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to stat remote archive: %w", err)
	}
	totalBytes, _ := strconv.ParseInt(strings.TrimSpace(string(outSize)), 10, 64)
	if totalBytes <= 0 {
		return "", fmt.Errorf("remote archive is empty or missing: %s", remotePath)
	}

	if err := os.MkdirAll(filepath.Dir(localDestPath), 0755); err != nil {
		return "", fmt.Errorf("failed to create local directory: %w", err)
	}

	outFile, err := os.CreateTemp(filepath.Dir(localDestPath), ".tamestack-download-*.part")
	if err != nil {
		return "", fmt.Errorf("failed to create local staging file: %w", err)
	}
	partPath := outFile.Name()
	if err := outFile.Chmod(0600); err != nil {
		outFile.Close()
		os.Remove(partPath)
		return "", fmt.Errorf("failed to secure local staging file: %w", err)
	}
	completed := false
	defer func() {
		if !completed {
			_ = os.Remove(partPath)
		}
	}()

	hasher := sha256.New()
	multiWriter := io.MultiWriter(outFile, hasher)

	sftpClient, err := client.SFTP()
	if err != nil {
		outFile.Close()
		os.Remove(partPath)
		return "", fmt.Errorf("failed to start sftp subsystem: %w", err)
	}

	remoteFile, err := sftpClient.Open(stageFile)
	if err != nil {
		outFile.Close()
		os.Remove(partPath)
		return "", fmt.Errorf("failed to open private staged file via SFTP: %w", err)
	}
	defer remoteFile.Close()

	buf := make([]byte, 64*1024)
	var transferred int64

	for {
		if ctx.Err() != nil {
			_ = outFile.Close()
			return "", ctx.Err()
		}

		n, rErr := remoteFile.Read(buf)
		if n > 0 {
			if _, wErr := multiWriter.Write(buf[:n]); wErr != nil {
				_ = outFile.Close()
				return "", fmt.Errorf("failed writing to local file: %w", wErr)
			}
			transferred += int64(n)
			if progress != nil {
				progress(transferred, totalBytes)
			}
		}

		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = outFile.Close()
			return "", fmt.Errorf("error reading from remote SFTP stream: %w", rErr)
		}
	}

	if transferred != totalBytes {
		_ = outFile.Close()
		return "", fmt.Errorf("download size mismatch: received %d bytes, expected %d", transferred, totalBytes)
	}
	if err := outFile.Sync(); err != nil {
		_ = outFile.Close()
		return "", fmt.Errorf("failed to sync downloaded file: %w", err)
	}
	if err := outFile.Close(); err != nil {
		return "", fmt.Errorf("failed to close downloaded file: %w", err)
	}

	if err := VerifyLocalArchiveIntegrity(partPath); err != nil {
		return "", fmt.Errorf("downloaded archive integrity check failed (corrupted or truncated): %w", err)
	}

	if err := os.Rename(partPath, localDestPath); err != nil {
		return "", fmt.Errorf("failed to finalize downloaded file: %w", err)
	}
	completed = true

	checksum := hex.EncodeToString(hasher.Sum(nil))
	return checksum, nil
}

// VerifyLocalArchiveIntegrity tests whether the downloaded gzip/tar archive can be parsed cleanly.
func VerifyLocalArchiveIntegrity(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer f.Close()

	// Check gzip header.
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("invalid gzip header: %w", err)
	}
	defer gz.Close()

	if strings.HasSuffix(filePath, ".tar.gz") || strings.HasSuffix(filePath, ".tgz") {
		tr := tar.NewReader(gz)
		for {
			_, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return fmt.Errorf("corrupted tar archive stream: %w", err)
			}
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return fmt.Errorf("corrupted tar entry data: %w", err)
			}
		}
	} else {
		// Consume the entire gzip stream so the trailer checksum is verified.
		if _, err := io.Copy(io.Discard, gz); err != nil {
			return fmt.Errorf("corrupted gzip stream: %w", err)
		}
	}

	return nil
}
