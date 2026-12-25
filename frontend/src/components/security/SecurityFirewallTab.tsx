import React from 'react';
import {
  Shield,
  ShieldCheck,
  ShieldAlert,
  Download,
  Unlock,
  Lock,
  Plus,
  RefreshCw,
  Pencil,
  Trash2,
} from 'lucide-react';
import { security } from '../../../wailsjs/go/models';
import { ServerRecord } from '../../types';
import { LoadingState } from '../LoadingState';
import { useTranslation } from '../../i18n/LanguageContext';

interface SecurityFirewallTabProps {
  currentServer?: ServerRecord;
  firewallStatus: security.FirewallStatus | null;
  isFirewallLoading: boolean;
  onOpenInstallFirewall: () => void;
  onToggleFirewall: (enable: boolean) => void;
  onAddRule: () => void;
  onEditRule: (rule: security.FirewallRule) => void;
  onDeleteRule: (ruleNumber: number, port: string, protocol: string) => void;
}

export const SecurityFirewallTab: React.FC<SecurityFirewallTabProps> = ({
  currentServer,
  firewallStatus,
  isFirewallLoading,
  onOpenInstallFirewall,
  onToggleFirewall,
  onAddRule,
  onEditRule,
  onDeleteRule,
}) => {
  const { t } = useTranslation();

  if (isFirewallLoading && !firewallStatus) {
    return (
      <LoadingState
        type="cards"
        title={t('security.pollFirewallTitle')}
        subtitle={t('security.pollFirewallSubtitle', { server: currentServer?.name || '' })}
      />
    );
  }

  if (firewallStatus?.type === 'none') {
    return (
      <div className="bg-surface-850 border border-amber-500/20 rounded-xl p-8 text-center space-y-4 shadow-sm">
        <div className="w-16 h-16 rounded-2xl bg-amber-500/10 border border-amber-500/20 flex items-center justify-center text-amber-400 mx-auto">
          <ShieldAlert className="w-8 h-8" />
        </div>
        <h3 className="text-lg font-bold text-slate-100">{t('security.firewallNotInstalledTitle')}</h3>
        <p className="text-sm text-slate-400 max-w-lg mx-auto">
          {t('security.firewallNotInstalledDesc')}
        </p>
        <button
          onClick={onOpenInstallFirewall}
          className="inline-flex items-center gap-2 px-5 py-2.5 bg-emerald-600 hover:bg-emerald-500 text-white rounded-lg text-sm font-medium transition shadow-lg shadow-emerald-900/20"
        >
          <Download className="w-4 h-4" />
          {t('security.installFirewallBtn')}
        </button>
      </div>
    );
  }

  return (
    <div className="space-y-6">
      <div className="bg-surface-850 border border-slate-800 rounded-2xl p-5 flex flex-col md:flex-row md:items-center justify-between gap-4 shadow-sm">
        <div className="flex items-center gap-4">
          <div
            className={`w-12 h-12 rounded-xl flex items-center justify-center ${
              firewallStatus?.is_active
                ? 'bg-emerald-500/10 text-emerald-400 border border-emerald-500/20'
                : 'bg-rose-500/10 text-rose-400 border border-rose-500/20'
            }`}
          >
            {firewallStatus?.is_active ? (
              <ShieldCheck className="w-6 h-6" />
            ) : (
              <ShieldAlert className="w-6 h-6" />
            )}
          </div>
          <div>
            <div className="flex items-center gap-2">
              <h3 className="text-base font-semibold text-slate-100">
                {t('security.firewallStatusLabel', { type: firewallStatus?.type?.toUpperCase() || 'UFW' })}
              </h3>
              <span
                className={`px-2 py-0.5 text-xs font-medium rounded-full ${
                  firewallStatus?.is_active
                    ? 'bg-emerald-500/20 text-emerald-300'
                    : 'bg-rose-500/20 text-rose-300'
                }`}
              >
                {firewallStatus?.is_active ? t('security.active') : t('security.inactive')}
              </span>
            </div>
            <p className="text-xs text-slate-400 mt-0.5">
              {t('security.defaultIncoming')}{' '}
              <strong className="text-slate-200">{firewallStatus?.default_incoming || 'deny'}</strong> |{' '}
              {t('security.defaultOutgoing')}{' '}
              <strong className="text-slate-200">{firewallStatus?.default_outgoing || 'allow'}</strong>
            </p>
          </div>
        </div>

        <div className="flex items-center gap-3">
          {firewallStatus?.is_active ? (
            <button
              onClick={() => onToggleFirewall(false)}
              className="flex items-center gap-2 px-4 py-2 bg-rose-500/10 hover:bg-rose-500/20 border border-rose-500/30 text-rose-300 text-xs font-medium rounded-lg transition"
            >
              <Unlock className="w-4 h-4" />
              {t('security.disableFirewallBtn')}
            </button>
          ) : (
            <button
              onClick={() => onToggleFirewall(true)}
              className="flex items-center gap-2 px-4 py-2 bg-emerald-600 hover:bg-emerald-500 text-white text-xs font-medium rounded-lg transition shadow-lg shadow-emerald-900/20"
            >
              <Lock className="w-4 h-4" />
              {t('security.enableFirewallBtn')}
            </button>
          )}

          <button
            onClick={onAddRule}
            className="flex items-center gap-2 px-4 py-2 bg-slate-800 hover:bg-slate-700 text-slate-100 text-xs font-medium rounded-lg border border-slate-700/60 transition"
          >
            <Plus className="w-4 h-4 text-emerald-400" />
            {t('security.addRule')}
          </button>
        </div>
      </div>

      <div className="bg-surface-850 border border-slate-800 rounded-2xl overflow-hidden shadow-sm">
        <div className="px-6 py-4 border-b border-slate-800 flex items-center justify-between">
          <div>
            <h4 className="text-sm font-semibold text-slate-200">{t('security.rulesTableTitle')}</h4>
            <p className="text-xs text-slate-400">
              {t('security.totalRules')}{' '}
              <span className="font-semibold text-slate-200">
                {firewallStatus?.rules?.length || 0}
              </span>
            </p>
          </div>
        </div>

        {isFirewallLoading ? (
          <div className="p-12 text-center text-slate-400 flex flex-col items-center justify-center gap-3">
            <RefreshCw className="w-6 h-6 animate-spin text-emerald-400" />
            <span className="text-sm">{t('security.readingConfig')}</span>
          </div>
        ) : !firewallStatus?.rules || firewallStatus.rules.length === 0 ? (
          <div className="p-12 text-center text-slate-400">
            <Shield className="w-10 h-10 mx-auto text-slate-500 mb-2 opacity-50" />
            <p className="text-sm">{t('security.noRulesYet')}</p>
            <p className="text-xs text-slate-500 mt-1">{t('security.noRulesHint')}</p>
          </div>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead className="bg-slate-900/60 text-slate-400 border-b border-slate-800">
                <tr>
                  <th className="py-3 px-4 font-medium">#</th>
                  <th className="py-3 px-4 font-medium">{t('security.colPort')}</th>
                  <th className="py-3 px-4 font-medium">{t('security.colProto')}</th>
                  <th className="py-3 px-4 font-medium">{t('security.colAction')}</th>
                  <th className="py-3 px-4 font-medium">{t('security.colFrom')}</th>
                  <th className="py-3 px-4 font-medium">{t('security.colDirection')}</th>
                  <th className="py-3 px-4 font-medium">{t('security.colComment')}</th>
                  <th className="py-3 px-4 font-medium text-right">{t('security.colActions')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-800/60">
                {firewallStatus.rules.map((rule, idx) => {
                  const isSSHPort =
                    rule.port === String(currentServer?.port) ||
                    (currentServer?.port === 0 && rule.port === '22');

                  return (
                    <tr key={idx} className="hover:bg-slate-800/40 transition">
                      <td className="py-3 px-4 font-mono text-slate-400">
                        {rule.number || idx + 1}
                      </td>
                      <td className="py-3 px-4 font-mono font-medium text-slate-200">
                        <span className="flex items-center gap-2">
                          {rule.port}
                          {isSSHPort && (
                            <span className="px-1.5 py-0.5 text-[10px] bg-blue-500/20 text-blue-300 rounded font-sans">
                              SSH
                            </span>
                          )}
                        </span>
                      </td>
                      <td className="py-3 px-4 text-slate-300 uppercase font-mono">
                        {rule.protocol || 'any'}
                      </td>
                      <td className="py-3 px-4">
                        <span
                          className={`px-2 py-0.5 rounded text-[11px] font-semibold ${
                            rule.action === 'ALLOW'
                              ? 'bg-emerald-500/20 text-emerald-300'
                              : rule.action === 'LIMIT'
                              ? 'bg-amber-500/20 text-amber-300'
                              : 'bg-rose-500/20 text-rose-300'
                          }`}
                        >
                          {rule.action}
                        </span>
                      </td>
                      <td className="py-3 px-4 text-slate-300 font-mono">
                        {rule.from_ip || t('security.sourceAnywhere')}
                      </td>
                      <td className="py-3 px-4 text-slate-400 uppercase">
                        {rule.direction || 'IN'}
                      </td>
                      <td className="py-3 px-4 text-slate-400 italic">
                        {rule.comment || '—'}
                      </td>
                      <td className="py-3 px-4 text-right">
                        <div className="flex items-center justify-end gap-1">
                          <button
                            onClick={() => onEditRule(rule)}
                            className="p-1 text-slate-400 hover:text-indigo-400 hover:bg-indigo-500/10 rounded transition"
                            title={t('security.editRuleTooltip')}
                          >
                            <Pencil className="w-4 h-4" />
                          </button>
                          <button
                            onClick={() => onDeleteRule(rule.number, rule.port, rule.protocol)}
                            className="p-1 text-slate-400 hover:text-rose-400 hover:bg-rose-500/10 rounded transition"
                            title={t('security.deleteRuleTooltip')}
                          >
                            <Trash2 className="w-4 h-4" />
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  );
};
