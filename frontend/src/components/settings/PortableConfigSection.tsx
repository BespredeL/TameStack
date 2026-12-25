import React, { useState } from 'react';
import { Download, Upload, Trash2, CheckCircle2, AlertTriangle, Shield } from 'lucide-react';
import {
  ExportEncryptedConfig,
  ImportEncryptedConfig,
  PruneOldData,
} from '../../../wailsjs/go/main/App';
import { Button, Input } from '../ui';
import { useTranslation } from '../../i18n/LanguageContext';
import { getErrorMessage } from '../../utils/errors';

interface PortableConfigSectionProps {
  onDataChanged?: () => void;
}

export const PortableConfigSection: React.FC<PortableConfigSectionProps> = ({ onDataChanged }) => {
  const { language } = useTranslation();
  const isRu = language !== 'en';

  const [password, setPassword] = useState('');
  const [retentionDays, setRetentionDays] = useState(30);
  const [busy, setBusy] = useState<'export' | 'import' | 'prune' | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const handleExport = async () => {
    if (!password.trim()) {
      setError(isRu ? 'Введите пароль для шифрования файла экспорта.' : 'Enter a passphrase to encrypt the export file.');
      return;
    }
    setBusy('export');
    setNotice(null);
    setError(null);
    try {
      const path = await ExportEncryptedConfig(password);
      if (path) {
        setNotice(isRu ? `Конфигурация сохранена: ${path}` : `Configuration exported to: ${path}`);
      }
    } catch (err) {
      setError(getErrorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  const handleImport = async () => {
    if (!password.trim()) {
      setError(isRu ? 'Введите пароль для расшифровки файла.' : 'Enter the passphrase to decrypt the import file.');
      return;
    }
    setBusy('import');
    setNotice(null);
    setError(null);
    try {
      const count = await ImportEncryptedConfig(password);
      if (count > 0) {
        setNotice(isRu ? `Импортировано записей: ${count}` : `Imported records: ${count}`);
        onDataChanged?.();
      }
    } catch (err) {
      setError(getErrorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  const handlePrune = async () => {
    setBusy('prune');
    setNotice(null);
    setError(null);
    try {
      const res = await PruneOldData(retentionDays);
      setNotice(
        isRu
          ? `Удалено: задач ${res.tasks_deleted}, логов ${res.task_logs_deleted}, AI-аудит ${res.ai_audits_deleted}, сканов ${res.scan_history_deleted}, метрик ${res.metrics_deleted}`
          : `Pruned: ${res.tasks_deleted} tasks, ${res.task_logs_deleted} logs, ${res.ai_audits_deleted} AI audits, ${res.scan_history_deleted} scans, ${res.metrics_deleted} metrics`
      );
      onDataChanged?.();
    } catch (err) {
      setError(getErrorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  return (
    <div className="bg-surface-850 border border-slate-800 rounded-2xl p-6 space-y-5 shadow-sm">
      <div className="flex items-start gap-3">
        <div className="p-2 rounded-xl bg-indigo-500/10 border border-indigo-500/20 text-indigo-400 shrink-0">
          <Shield className="w-5 h-5" />
        </div>
        <div>
          <h3 className="text-sm font-bold text-white">
            {isRu ? 'Перенос конфигурации и очистка истории' : 'Portable Config & History Retention'}
          </h3>
          <p className="text-xs text-slate-400 mt-0.5">
            {isRu
              ? 'Зашифрованный экспорт/импорт (AES-256-GCM) метаданных серверов, настроек AI и памяти, а также очистка старых записей.'
              : 'AES-256-GCM encrypted export/import of server metadata, AI settings and memory, plus pruning of old historical records.'}
          </p>
        </div>
      </div>

      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div className="space-y-3 p-4 rounded-xl bg-slate-900/50 border border-slate-800">
          <label className="block text-xs font-semibold text-slate-300">
            {isRu ? 'Пароль архива (.tsexp)' : 'Archive Passphrase (.tsexp)'}
          </label>
          <Input
            type="password"
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            placeholder="••••••••••••"
            className="font-mono"
          />
          <div className="flex flex-wrap gap-2">
            <Button
              variant="secondary"
              size="sm"
              loading={busy === 'export'}
              disabled={busy !== null}
              onClick={handleExport}
              icon={<Download className="w-3.5 h-3.5" />}
            >
              {isRu ? 'Экспорт' : 'Export'}
            </Button>
            <Button
              variant="secondary"
              size="sm"
              loading={busy === 'import'}
              disabled={busy !== null}
              onClick={handleImport}
              icon={<Upload className="w-3.5 h-3.5" />}
            >
              {isRu ? 'Импорт' : 'Import'}
            </Button>
          </div>
        </div>

        <div className="space-y-3 p-4 rounded-xl bg-slate-900/50 border border-slate-800">
          <label className="block text-xs font-semibold text-slate-300">
            {isRu ? 'Хранить историю (дней)' : 'Retention Window (days)'}
          </label>
          <Input
            type="number"
            min={1}
            max={365}
            value={retentionDays}
            onChange={(e) => setRetentionDays(Math.max(1, parseInt(e.target.value, 10) || 30))}
            className="font-mono"
          />
          <Button
            variant="danger"
            size="sm"
            loading={busy === 'prune'}
            disabled={busy !== null}
            onClick={handlePrune}
            icon={<Trash2 className="w-3.5 h-3.5" />}
          >
            {isRu ? 'Очистить старые записи' : 'Prune Old Records'}
          </Button>
        </div>
      </div>

      {notice && (
        <div className="p-3 rounded-lg bg-emerald-950/40 border border-emerald-500/30 text-xs text-emerald-300 flex items-center gap-2">
          <CheckCircle2 className="w-4 h-4 shrink-0" />
          <span className="break-all">{notice}</span>
        </div>
      )}
      {error && (
        <div className="p-3 rounded-lg bg-rose-950/40 border border-rose-500/30 text-xs text-rose-300 flex items-center gap-2">
          <AlertTriangle className="w-4 h-4 shrink-0" />
          <span>{error}</span>
        </div>
      )}
    </div>
  );
};
