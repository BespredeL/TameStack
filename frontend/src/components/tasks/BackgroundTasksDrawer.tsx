import React from 'react';
import { Pause, Play, Ban, Terminal, X, Loader2, CheckCircle2, AlertCircle, Clock, ListTodo } from 'lucide-react';
import { TaskRecord, ServerRecord } from '../../types';
import { PauseTask, ResumeTask, CancelTask } from '../../../wailsjs/go/main/App';
import { useTranslation } from '../../i18n/LanguageContext';
import { usePrivacy } from '../../context/PrivacyContext';
import { useConfirm } from '../../context/ConfirmContext';
import { localizeTaskTitle, localizeTaskStep } from '../../utils/taskI18n';

interface BackgroundTasksDrawerProps {
  isOpen: boolean;
  onClose: () => void;
  tasks: TaskRecord[];
  servers: ServerRecord[];
  onOpenTask: (task: TaskRecord) => void;
  onOpenAllTasks: () => void;
}

export const BackgroundTasksDrawer: React.FC<BackgroundTasksDrawerProps> = ({
  isOpen,
  onClose,
  tasks,
  servers,
  onOpenTask,
  onOpenAllTasks,
}) => {
  const { t } = useTranslation();
  const confirm = useConfirm();
  const { maskServerName, maskText } = usePrivacy();

  if (!isOpen) return null;

  const serverMap = new Map(servers.map((s) => [s.id, s.name]));
  const activeTasks = tasks.filter(
    (tk) => tk.status === 'running' || tk.status === 'paused' || tk.status === 'pending'
  );
  const recentTasks = tasks
    .filter((tk) => tk.status !== 'running' && tk.status !== 'paused' && tk.status !== 'pending')
    .slice(0, 4);
  const visibleTasks = [...activeTasks, ...recentTasks];

  const handlePause = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    await PauseTask(id).catch((err) => alert(err instanceof Error ? err.message : String(err)));
  };

  const handleResume = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    await ResumeTask(id).catch((err) => alert(err instanceof Error ? err.message : String(err)));
  };

  const handleCancel = async (e: React.MouseEvent, id: string) => {
    e.stopPropagation();
    if (!(await confirm(t('tasks.cancelConfirm'), { danger: true }))) return;
    await CancelTask(id).catch((err) => alert(err instanceof Error ? err.message : String(err)));
  };

  return (
    <>
      <div className="fixed inset-0 z-40" onClick={onClose} />
      <div className="fixed top-16 right-4 z-50 w-96 max-w-[calc(100vw-2rem)] bg-slate-900/95 border border-slate-700/80 rounded-2xl shadow-2xl shadow-black/70 backdrop-blur-xl overflow-hidden animate-in fade-in slide-in-from-top-2 duration-150">
        <div className="px-4 py-3 border-b border-slate-800 flex items-center justify-between">
          <div className="flex items-center gap-2">
            <ListTodo className="w-4 h-4 text-indigo-400" />
            <span className="text-xs font-bold text-white">{t('tasks.drawerTitle')}</span>
            {activeTasks.length > 0 && (
              <span className="px-1.5 py-0.5 rounded-full text-[10px] font-bold bg-indigo-500/20 text-indigo-300 border border-indigo-500/30">
                {activeTasks.length}
              </span>
            )}
          </div>
          <div className="flex items-center gap-2">
            <button
              onClick={() => {
                onClose();
                onOpenAllTasks();
              }}
              className="text-[11px] font-medium text-indigo-400 hover:text-indigo-300 cursor-pointer"
            >
              {t('tasks.viewAllTasks')}
            </button>
            <button
              onClick={onClose}
              className="p-1 rounded-lg text-slate-400 hover:text-white hover:bg-slate-800 cursor-pointer"
            >
              <X className="w-3.5 h-3.5" />
            </button>
          </div>
        </div>

        <div className="max-h-96 overflow-y-auto divide-y divide-slate-800/70">
          {visibleTasks.length === 0 ? (
            <div className="py-8 px-4 text-center text-xs text-slate-500">
              {t('tasks.noActiveTasks')}
            </div>
          ) : (
            visibleTasks.map((tk) => {
              const isRunning = tk.status === 'running';
              const isPaused = tk.status === 'paused';
              const isPending = tk.status === 'pending';
              const isActive = isRunning || isPaused || isPending;
              const srvName = tk.server_id ? maskServerName(serverMap.get(tk.server_id) || tk.server_id) : t('tasks.systemGlobal');

              return (
                <div
                  key={tk.id}
                  onClick={() => {
                    onClose();
                    onOpenTask(tk);
                  }}
                  className="p-3 hover:bg-slate-800/50 transition cursor-pointer space-y-2"
                >
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1.5">
                        {isRunning && <Loader2 className="w-3.5 h-3.5 text-indigo-400 animate-spin shrink-0" />}
                        {isPaused && <Pause className="w-3.5 h-3.5 text-amber-400 shrink-0" />}
                        {isPending && <Clock className="w-3.5 h-3.5 text-slate-400 shrink-0" />}
                        {tk.status === 'completed' && <CheckCircle2 className="w-3.5 h-3.5 text-emerald-400 shrink-0" />}
                        {(tk.status === 'failed' || tk.status === 'cancelled') && (
                          <AlertCircle className="w-3.5 h-3.5 text-rose-400 shrink-0" />
                        )}
                        <span className="text-xs font-semibold text-white truncate">
                          {maskText(localizeTaskTitle(tk, t))}
                        </span>
                      </div>
                      <div className="text-[10px] text-slate-400 mt-0.5 truncate">
                        {srvName} • {maskText(localizeTaskStep(tk.current_step, t) || tk.status)}
                      </div>
                    </div>

                    <div className="flex items-center gap-1 shrink-0">
                      {(isRunning || isPending) && (
                        <button
                          onClick={(e) => handlePause(e, tk.id)}
                          className="p-1 rounded bg-amber-500/15 hover:bg-amber-500/25 text-amber-300 border border-amber-500/30 transition cursor-pointer"
                          title={t('tasks.pauseBtn')}
                        >
                          <Pause className="w-3 h-3" />
                        </button>
                      )}
                      {isPaused && (
                        <button
                          onClick={(e) => handleResume(e, tk.id)}
                          className="p-1 rounded bg-emerald-500/15 hover:bg-emerald-500/25 text-emerald-300 border border-emerald-500/30 transition cursor-pointer"
                          title={t('tasks.resumeBtn')}
                        >
                          <Play className="w-3 h-3" />
                        </button>
                      )}
                      {isActive && (
                        <button
                          onClick={(e) => handleCancel(e, tk.id)}
                          className="p-1 rounded bg-rose-500/15 hover:bg-rose-500/25 text-rose-300 border border-rose-500/30 transition cursor-pointer"
                          title={t('tasks.stopBtn')}
                        >
                          <Ban className="w-3 h-3" />
                        </button>
                      )}
                      <button
                        onClick={(e) => {
                          e.stopPropagation();
                          onClose();
                          onOpenTask(tk);
                        }}
                        className="p-1 rounded bg-slate-800 hover:bg-slate-700 text-slate-300 transition cursor-pointer"
                        title={t('tasks.inspectLogs')}
                      >
                        <Terminal className="w-3 h-3" />
                      </button>
                    </div>
                  </div>

                  {isActive && (
                    <div className="w-full h-1 bg-slate-800 rounded-full overflow-hidden">
                      <div
                        className={`h-full transition-all duration-300 ${
                          isPaused ? 'bg-amber-500' : 'bg-indigo-500'
                        }`}
                        style={{ width: `${tk.progress || 0}%` }}
                      />
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>
      </div>
    </>
  );
};
