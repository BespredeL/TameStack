import React from 'react';
import { History, ShieldAlert, CheckCircle2, Trash2, Loader2 } from 'lucide-react';
import { ModalShell } from '../common/ModalShell';
import { security } from '../../../wailsjs/go/models';
import { useTranslation } from '../../i18n/LanguageContext';
import { Button } from '../ui';

interface ScanHistoryModalProps {
  onClose: () => void;
  items: security.FileSecurityHistoryItem[];
  isLoading: boolean;
  onDelete: (id: string) => Promise<void>;
}

export const ScanHistoryModal: React.FC<ScanHistoryModalProps> = ({
  onClose,
  items,
  isLoading,
  onDelete,
}) => {
  const { t } = useTranslation();

  return (
    <ModalShell
      onClose={onClose}
      size="4xl"
      className="max-h-[85vh]"
      icon={<History className="w-5 h-5 text-indigo-400" />}
      iconClassName=""
      title={t('fileScanner.historyModalTitle')}
      subtitle={t('fileScanner.historySubtitle')}
    >
      <div className="p-6 overflow-y-auto space-y-4 flex-1">
        {isLoading && items.length === 0 ? (
          <div className="py-10 text-center text-slate-400 text-xs flex items-center justify-center gap-2">
            <Loader2 className="w-4 h-4 animate-spin text-indigo-400" />
            <span>{t('common.loading')}</span>
          </div>
        ) : items.length === 0 ? (
          <div className="p-8 text-center border border-dashed border-slate-800 rounded-xl text-slate-500 text-xs">
            {t('fileScanner.emptyHistoryText')}
          </div>
        ) : (
          <div className="divide-y divide-slate-800 border border-slate-800 rounded-xl bg-slate-950 overflow-hidden">
            {items.map((item) => (
              <div key={item.id} className="p-3.5 flex items-center justify-between gap-4">
                <div className="min-w-0 space-y-1 flex-1">
                  <div className="flex items-center gap-2 flex-wrap">
                    <span
                      className={`px-2 py-0.5 rounded text-[10px] font-bold uppercase ${
                        item.scan_type === 'snapshot_diff'
                          ? 'bg-indigo-500/20 text-indigo-300 border border-indigo-500/30'
                          : 'bg-slate-800 text-slate-300 border border-slate-700'
                      }`}
                    >
                      {item.scan_type === 'snapshot_diff'
                        ? t('fileScanner.historyTypeDiff')
                        : t('fileScanner.historyTypeScan')}
                    </span>
                    <span className="font-mono text-xs text-white truncate" title={item.base_path}>
                      {item.base_path}
                    </span>
                    <span className="text-[11px] text-slate-500 font-mono">
                      {item.created_at}
                    </span>
                  </div>
                  <div className="flex items-center gap-3 text-[11px] text-slate-400 font-mono">
                    {item.threat_count > 0 ? (
                      <span className="text-rose-400 flex items-center gap-1 font-semibold">
                        <ShieldAlert className="w-3.5 h-3.5" />
                        {item.threat_count}
                      </span>
                    ) : (
                      <span className="text-emerald-400 flex items-center gap-1">
                        <CheckCircle2 className="w-3.5 h-3.5" />
                        0
                      </span>
                    )}
                    <span>•</span>
                    <span>{item.summary}</span>
                    <span>•</span>
                    <span>{t('fileScanner.scanDurationMs', { ms: item.duration_ms })}</span>
                  </div>
                </div>

                <button
                  onClick={() => onDelete(item.id)}
                  className="p-1.5 rounded text-slate-500 hover:text-rose-400 hover:bg-rose-500/10 transition cursor-pointer shrink-0"
                  title={t('common.delete')}
                >
                  <Trash2 className="w-3.5 h-3.5" />
                </button>
              </div>
            ))}
          </div>
        )}
      </div>

      <div className="px-6 py-3 border-t border-slate-800 bg-slate-950 flex items-center justify-end">
        <Button variant="secondary" size="sm" onClick={onClose}>
          {t('fileScanner.closeWindowBtn')}
        </Button>
      </div>
    </ModalShell>
  );
};
