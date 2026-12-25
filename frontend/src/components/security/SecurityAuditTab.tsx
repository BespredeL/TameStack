import React from 'react';
import { Zap, CheckCircle2, AlertTriangle, XCircle } from 'lucide-react';
import { security } from '../../../wailsjs/go/models';
import { ServerRecord } from '../../types';
import { LoadingState } from '../LoadingState';
import { useTranslation } from '../../i18n/LanguageContext';

interface SecurityAuditTabProps {
  currentServer?: ServerRecord;
  auditReport: security.SecurityAuditReport | null;
  isAuditLoading: boolean;
  onLoadAudit: () => void;
  onApplyFix: (fixKey: string) => void;
  localizeAuditCheck: (
    chk: security.SecurityCheckItem,
    t: (key: string, params?: Record<string, string | number>) => string
  ) => { title: string; details: string; recommendation: string };
}

export const SecurityAuditTab: React.FC<SecurityAuditTabProps> = ({
  currentServer,
  auditReport,
  isAuditLoading,
  onLoadAudit,
  onApplyFix,
  localizeAuditCheck,
}) => {
  const { t } = useTranslation();

  if (isAuditLoading) {
    return (
      <LoadingState
        type="table"
        title={t('security.auditTitle')}
        subtitle={t('security.auditSubtitle', { server: currentServer?.name || '' })}
      />
    );
  }

  if (!auditReport) {
    return (
      <div className="bg-surface-850 border border-slate-800 rounded-2xl p-8 text-center space-y-4 shadow-sm">
        <Zap className="w-12 h-12 mx-auto text-emerald-400" />
        <h3 className="text-lg font-bold text-slate-100">{t('security.noAuditYetTitle')}</h3>
        <button
          onClick={onLoadAudit}
          className="px-5 py-2.5 bg-emerald-600 hover:bg-emerald-500 text-white rounded-lg text-sm font-medium transition shadow-lg shadow-emerald-900/20"
        >
          {t('security.runAuditBtn')}
        </button>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div className="bg-surface-850 border border-slate-800 rounded-2xl p-6 flex flex-col md:flex-row md:items-center justify-between gap-6 shadow-sm">
        <div className="flex items-center gap-5">
          <div
            className={`w-20 h-20 rounded-2xl flex flex-col items-center justify-center border font-bold ${
              auditReport.score >= 80
                ? 'bg-emerald-500/10 text-emerald-400 border-emerald-500/30'
                : auditReport.score >= 50
                ? 'bg-amber-500/10 text-amber-400 border-amber-500/30'
                : 'bg-rose-500/10 text-rose-400 border-rose-500/30'
            }`}
          >
            <span className="text-2xl">{auditReport.score}%</span>
            <span className="text-[10px] font-normal tracking-wide uppercase">{t('security.ratingLabel')}</span>
          </div>
          <div>
            <h3 className="text-lg font-bold text-slate-100">
              {t('security.ratingLabel')}:{' '}
              {auditReport.score >= 80
                ? t('security.protectionHigh')
                : auditReport.score >= 50
                ? t('security.protectionMedium')
                : t('security.protectionCritical')}
            </h3>
            <p className="text-xs text-slate-400 mt-1 max-w-lg">{t('security.protectionDesc')}</p>
          </div>
        </div>

        <button
          onClick={onLoadAudit}
          className="px-4 py-2 bg-slate-800 hover:bg-slate-700 text-slate-200 border border-slate-700/60 text-xs font-medium rounded-lg transition shrink-0"
        >
          {t('security.recheckBtn')}
        </button>
      </div>

      <div className="space-y-3">
        <h4 className="text-sm font-semibold text-slate-200">
          {t('security.checkResults', { count: auditReport.checks?.length || 0 })}
        </h4>

        <div className="grid grid-cols-1 gap-3">
          {auditReport.checks?.map((chk) => {
            const localized = localizeAuditCheck(chk, t);
            return (
              <div
                key={chk.key}
                className="bg-surface-850 border border-slate-800 hover:border-slate-700 rounded-xl p-4 flex flex-col md:flex-row md:items-center justify-between gap-4 shadow-sm transition-all"
              >
                <div className="flex items-start gap-3.5">
                  <div className="mt-0.5">
                    {chk.status === 'pass' ? (
                      <CheckCircle2 className="w-5 h-5 text-emerald-400" />
                    ) : chk.status === 'warning' ? (
                      <AlertTriangle className="w-5 h-5 text-amber-400" />
                    ) : (
                      <XCircle className="w-5 h-5 text-rose-400" />
                    )}
                  </div>
                  <div>
                    <h5 className="text-sm font-medium text-slate-200">{localized.title}</h5>
                    <p className="text-xs text-slate-400 mt-0.5">{localized.details}</p>
                    {localized.recommendation && (
                      <p className="text-xs text-emerald-400/90 mt-1 font-mono">
                        {t('security.tipPrefix')} {localized.recommendation}
                      </p>
                    )}
                  </div>
                </div>

                {chk.can_auto_fix && chk.status !== 'pass' && (
                  <button
                    onClick={() => onApplyFix(chk.key)}
                    className="flex items-center gap-1.5 px-3 py-1.5 bg-emerald-600 hover:bg-emerald-500 text-white rounded-lg text-xs font-medium transition shadow-md shrink-0"
                  >
                    <Zap className="w-3.5 h-3.5" />
                    {t('security.fix1Click')}
                  </button>
                )}
              </div>
            );
          })}
        </div>
      </div>

      <div className="bg-surface-850 border border-slate-800 rounded-2xl overflow-hidden shadow-sm mt-6">
        <div className="px-6 py-4 border-b border-slate-800">
          <h4 className="text-sm font-semibold text-slate-200">{t('security.listeningPortsTitle')}</h4>
          <p className="text-xs text-slate-400">{t('security.listeningPortsDesc')}</p>
        </div>

        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <thead className="bg-slate-900/60 text-slate-400 border-b border-slate-800">
              <tr>
                <th className="py-3 px-4 font-medium">{t('security.colProto')}</th>
                <th className="py-3 px-4 font-medium">{t('security.colListeningPort')}</th>
                <th className="py-3 px-4 font-medium">{t('security.colLocalAddress')}</th>
                <th className="py-3 px-4 font-medium">{t('security.colProcess')}</th>
                <th className="py-3 px-4 font-medium">PID</th>
                <th className="py-3 px-4 font-medium">{t('security.colExposure')}</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-slate-800/60 font-mono">
              {auditReport.listening_ports?.map((p, idx) => (
                <tr key={idx} className="hover:bg-slate-800/40 transition">
                  <td className="py-2.5 px-4 uppercase text-slate-400">{p.protocol}</td>
                  <td className="py-2.5 px-4 font-bold text-slate-200">{p.port}</td>
                  <td className="py-2.5 px-4 text-slate-300">{p.local_address}</td>
                  <td className="py-2.5 px-4 text-emerald-400 font-sans font-medium">{p.process}</td>
                  <td className="py-2.5 px-4 text-slate-400">{p.pid}</td>
                  <td className="py-2.5 px-4 font-sans">
                    {p.is_public ? (
                      <span className="px-2 py-0.5 rounded text-[11px] bg-rose-500/20 text-rose-300 font-medium">
                        {t('security.publicExposure')}
                      </span>
                    ) : (
                      <span className="px-2 py-0.5 rounded text-[11px] bg-slate-700 text-slate-300 font-medium">
                        {t('security.localExposure')}
                      </span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  );
};
