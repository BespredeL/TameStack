import React from 'react';
import { Archive, RotateCcw, Trash2, Loader2 } from 'lucide-react';
import { ModalShell } from '../common/ModalShell';
import { security } from '../../../wailsjs/go/models';
import { useTranslation } from '../../i18n/LanguageContext';
import { Button } from '../ui';

interface QuarantineModalProps {
  onClose: () => void;
  items: security.FileSecurityQuarantineItem[];
  isLoading: boolean;
  onRestore: (item: security.FileSecurityQuarantineItem) => Promise<void>;
  onDelete: (item: security.FileSecurityQuarantineItem) => Promise<void>;
}

export const QuarantineModal: React.FC<QuarantineModalProps> = ({
  onClose,
  items,
  isLoading,
  onRestore,
  onDelete,
}) => {
  const { t } = useTranslation();

  return (
    <ModalShell
      onClose={onClose}
      size="4xl"
      className="max-h-[85vh]"
      icon={<Archive className="w-5 h-5 text-amber-400" />}
      iconClassName=""
      title={t('fileScanner.quarantineModalTitle')}
      subtitle={t('fileScanner.quarantineSubtitle')}
    >
      <div className="p-6 overflow-y-auto space-y-4 flex-1">
        {isLoading && items.length === 0 ? (
          <div className="py-10 text-center text-slate-400 text-xs flex items-center justify-center gap-2">
            <Loader2 className="w-4 h-4 animate-spin text-indigo-400" />
            <span>{t('common.loading')}</span>
          </div>
        ) : items.length === 0 ? (
          <div className="p-8 text-center border border-dashed border-slate-800 rounded-xl text-slate-500 text-xs">
            {t('fileScanner.emptyQuarantineText')}
          </div>
        ) : (
          <div className="divide-y divide-slate-800 border border-slate-800 rounded-xl bg-slate-950 overflow-hidden">
            {items.map((item) => (
              <div key={item.id} className="p-4 flex flex-col sm:flex-row sm:items-center justify-between gap-4">
                <div className="min-w-0 space-y-1 flex-1">
                  <div className="font-mono text-xs font-semibold text-white truncate" title={item.original_path}>
                    {item.original_path}
                  </div>
                  <div className="flex flex-wrap items-center gap-2 text-[11px] text-slate-400 font-mono">
                    <span>{item.formatted_size}</span>
                    <span>•</span>
                    <span>{item.permissions} ({item.owner})</span>
                    <span>•</span>
                    <span>{item.created_at}</span>
                  </div>
                  {item.reasons && (
                    <div className="text-[11px] text-amber-300/90 truncate" title={item.reasons}>
                      {item.reasons}
                    </div>
                  )}
                </div>

                <div className="flex items-center gap-2 shrink-0">
                  <Button
                    variant="secondary"
                    size="xs"
                    onClick={() => onRestore(item)}
                    icon={<RotateCcw className="w-3.5 h-3.5 text-emerald-400" />}
                  >
                    {t('fileScanner.restoreFromQuarantineBtn')}
                  </Button>
                  <button
                    onClick={() => onDelete(item)}
                    className="p-1.5 rounded-lg bg-rose-500/10 hover:bg-rose-500/20 text-rose-400 border border-rose-500/30 transition cursor-pointer"
                    title={t('common.delete')}
                  >
                    <Trash2 className="w-3.5 h-3.5" />
                  </button>
                </div>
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
