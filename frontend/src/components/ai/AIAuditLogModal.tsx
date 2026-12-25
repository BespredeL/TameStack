import React, { useEffect, useState } from 'react';
import { History, RefreshCw, CheckCircle2, XCircle, ShieldAlert } from 'lucide-react';
import { AIListToolAudits } from '../../../wailsjs/go/main/App';
import { ModalShell } from '../common/ModalShell';
import { Badge, Button, SearchInput } from '../ui';
import { useTranslation } from '../../i18n/LanguageContext';

interface AIAuditEntry {
  id: string;
  conversation_id: string;
  message_id: string;
  tool_name: string;
  arguments_json: string;
  risk_level: string;
  approved: boolean;
  executed_at: string;
  execution_duration_ms: number;
  success: boolean;
  error_message: string;
}

interface AIAuditLogModalProps {
  isOpen: boolean;
  onClose: () => void;
}

export const AIAuditLogModal: React.FC<AIAuditLogModalProps> = ({ isOpen, onClose }) => {
  const { language } = useTranslation();
  const isRu = language !== 'en';

  const [entries, setEntries] = useState<AIAuditEntry[]>([]);
  const [loading, setLoading] = useState(false);
  const [query, setQuery] = useState('');
  const [error, setError] = useState<string | null>(null);

  const loadAudits = async () => {
    setLoading(true);
    setError(null);
    try {
      const rows = await AIListToolAudits(200);
      setEntries((rows || []) as AIAuditEntry[]);
    } catch (err) {
      setError(String(err));
    } finally {
      setLoading(false);
    }
  };

  useEffect(() => {
    if (isOpen) {
      loadAudits();
    }
  }, [isOpen]);

  if (!isOpen) return null;

  const filtered = entries.filter((e) => {
    if (!query.trim()) return true;
    const q = query.toLowerCase();
    return (
      e.tool_name.toLowerCase().includes(q) ||
      e.risk_level.toLowerCase().includes(q) ||
      e.arguments_json.toLowerCase().includes(q) ||
      (e.error_message || '').toLowerCase().includes(q)
    );
  });

  return (
    <ModalShell
      onClose={onClose}
      size="4xl"
      className="max-h-[85vh]"
      icon={<History className="w-5 h-5" />}
      iconClassName="w-9 h-9 rounded-xl bg-indigo-500/20 text-indigo-400 border border-indigo-500/30 flex items-center justify-center shrink-0"
      title={isRu ? 'Журнал аудита AI-инструментов' : 'AI Tool Audit Log'}
      subtitle={
        isRu
          ? 'История выполненных инструментов, уровни риска и подтверждения'
          : 'History of executed tools, risk levels, and human approvals'
      }
      headerExtra={
        <Button
          variant="ghost"
          size="sm"
          onClick={loadAudits}
          loading={loading}
          icon={<RefreshCw className="w-3.5 h-3.5" />}
        >
          {isRu ? 'Обновить' : 'Refresh'}
        </Button>
      }
    >
      <div className="p-4 border-b border-slate-800">
        <SearchInput
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          placeholder={isRu ? 'Поиск по инструменту, риску или аргументам...' : 'Filter by tool, risk, or arguments...'}
        />
      </div>

      <div className="flex-1 overflow-y-auto p-4 space-y-2">
        {error && (
          <div className="p-3 rounded-lg bg-rose-500/10 border border-rose-500/30 text-xs text-rose-300">
            {error}
          </div>
        )}
        {!loading && filtered.length === 0 ? (
          <div className="text-center py-12 text-xs text-slate-400">
            {isRu ? 'Записи аудита не найдены.' : 'No audit entries found.'}
          </div>
        ) : (
          filtered.map((item) => (
            <div
              key={item.id}
              className="rounded-xl border border-slate-800 bg-slate-900/60 p-3 space-y-2 text-xs"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 min-w-0">
                  {item.success ? (
                    <CheckCircle2 className="w-4 h-4 text-emerald-400 shrink-0" />
                  ) : (
                    <XCircle className="w-4 h-4 text-rose-400 shrink-0" />
                  )}
                  <span className="font-mono font-semibold text-white truncate">{item.tool_name}</span>
                  <Badge
                    variant={item.risk_level === 'high' ? 'danger' : item.risk_level === 'medium' ? 'warning' : 'neutral'}
                    size="sm"
                  >
                    {item.risk_level}
                  </Badge>
                  {item.approved && (
                    <Badge variant="success" size="sm">
                      <ShieldAlert className="w-3 h-3 mr-1 inline" />
                      {isRu ? 'Подтверждено' : 'Approved'}
                    </Badge>
                  )}
                </div>
                <div className="flex items-center gap-3 text-[11px] text-slate-400 font-mono">
                  <span>{item.execution_duration_ms} ms</span>
                  <span>{new Date(item.executed_at).toLocaleString()}</span>
                </div>
              </div>

              <pre className="p-2 rounded-lg bg-slate-950 border border-slate-800/80 text-[11px] text-slate-300 overflow-x-auto max-h-24 font-mono">
                {item.arguments_json}
              </pre>
              {item.error_message && (
                <div className="text-[11px] text-rose-300 bg-rose-950/30 border border-rose-500/20 rounded-lg px-2.5 py-1.5 font-mono">
                  {item.error_message}
                </div>
              )}
            </div>
          ))
        )}
      </div>
    </ModalShell>
  );
};
