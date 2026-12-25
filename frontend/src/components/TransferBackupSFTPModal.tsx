import React, { useState } from 'react';
import { Send, CheckCircle2, AlertTriangle } from 'lucide-react';
import { TransferBackupSFTP } from '../../wailsjs/go/main/App';
import { db } from '../../wailsjs/go/models';
import { ServerRecord } from '../types';
import { ModalShell } from './common/ModalShell';
import { Button, Input, Select } from './ui';
import { useTranslation } from '../i18n/LanguageContext';
import { getErrorMessage } from '../utils/errors';

interface TransferBackupSFTPModalProps {
  sourceServerID: string;
  servers: ServerRecord[];
  backup: db.BackupRecord;
  onClose: () => void;
}

export const TransferBackupSFTPModal: React.FC<TransferBackupSFTPModalProps> = ({
  sourceServerID,
  servers,
  backup,
  onClose,
}) => {
  const { language } = useTranslation();
  const isRu = language !== 'en';

  const targets = servers.filter((s) => s.id !== sourceServerID);
  const [targetServerID, setTargetServerID] = useState(targets[0]?.id || '');
  const [targetDir, setTargetDir] = useState('/var/backups/tamestack');
  const [loading, setLoading] = useState(false);
  const [result, setResult] = useState<{ path: string; sha256: string } | null>(null);
  const [error, setError] = useState<string | null>(null);

  const handleTransfer = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!targetServerID || !targetDir.trim()) return;
    setLoading(true);
    setResult(null);
    setError(null);
    try {
      const res = await TransferBackupSFTP({
        source_server_id: sourceServerID,
        target_server_id: targetServerID,
        backup_id: backup.id,
        target_dir: targetDir.trim(),
      });
      setResult({ path: res.target_path, sha256: res.sha256 });
    } catch (err) {
      setError(getErrorMessage(err));
    } finally {
      setLoading(false);
    }
  };

  return (
    <ModalShell
      onClose={onClose}
      size="md"
      icon={<Send className="w-5 h-5" />}
      iconClassName="w-9 h-9 rounded-xl bg-cyan-500/20 text-cyan-400 border border-cyan-500/30 flex items-center justify-center shrink-0"
      title={isRu ? 'Перенос бэкапа по SFTP' : 'Transfer Backup via SFTP'}
      subtitle={backup.file_path}
    >
      <form onSubmit={handleTransfer} className="p-6 space-y-4">
        {targets.length === 0 ? (
          <div className="p-3 rounded-lg bg-amber-500/10 border border-amber-500/30 text-xs text-amber-300">
            {isRu
              ? 'Добавьте второй сервер, чтобы перенести резервную копию по SFTP.'
              : 'Add a second server to transfer backups over SFTP.'}
          </div>
        ) : (
          <>
            <div>
              <label className="block text-xs font-semibold text-slate-300 mb-1">
                {isRu ? 'Целевой сервер' : 'Target Server'}
              </label>
              <Select
                value={targetServerID}
                onChange={(e) => setTargetServerID(e.target.value)}
              >
                {targets.map((s) => (
                  <option key={s.id} value={s.id}>
                    {s.name} ({s.host}:{s.port})
                  </option>
                ))}
              </Select>
            </div>
            <div>
              <label className="block text-xs font-semibold text-slate-300 mb-1">
                {isRu ? 'Каталог назначения' : 'Destination Directory'}
              </label>
              <Input
                type="text"
                value={targetDir}
                onChange={(e) => setTargetDir(e.target.value)}
                className="font-mono"
                required
              />
            </div>
          </>
        )}

        {result && (
          <div className="p-3 rounded-lg bg-emerald-950/40 border border-emerald-500/30 text-xs text-emerald-300 space-y-1">
            <div className="flex items-center gap-2 font-semibold">
              <CheckCircle2 className="w-4 h-4 shrink-0" />
              <span>{isRu ? 'Передача завершена' : 'Transfer complete'}</span>
            </div>
            <div className="font-mono text-[11px] break-all">{result.path}</div>
            <div className="font-mono text-[10px] text-emerald-400/90 break-all">SHA-256: {result.sha256}</div>
          </div>
        )}

        {error && (
          <div className="p-3 rounded-lg bg-rose-950/40 border border-rose-500/30 text-xs text-rose-300 flex items-center gap-2">
            <AlertTriangle className="w-4 h-4 shrink-0" />
            <span>{error}</span>
          </div>
        )}

        <div className="flex items-center justify-end gap-2 pt-2">
          <Button type="button" variant="ghost" size="sm" onClick={onClose}>
            {isRu ? 'Закрыть' : 'Close'}
          </Button>
          {targets.length > 0 && (
            <Button
              type="submit"
              variant="primary"
              size="sm"
              loading={loading}
              icon={<Send className="w-3.5 h-3.5" />}
            >
              {isRu ? 'Перенести' : 'Transfer'}
            </Button>
          )}
        </div>
      </form>
    </ModalShell>
  );
};
