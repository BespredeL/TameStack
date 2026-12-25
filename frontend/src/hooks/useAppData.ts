import { useEffect, useRef, useState } from 'react';
import { ServerRecord, DiagnosticsRecord, TaskRecord, DashboardStats, TaskProgressPayload } from '../types';
import { ListServers, GetDiagnostics, GetDashboardStats, ListTasks } from '../../wailsjs/go/main/App';
import { EventsOn, EventsOff } from '../../wailsjs/runtime/runtime';
import { createRequestGeneration } from '../utils/requestGeneration';

export const useAppData = () => {
  const requestGeneration = useRef(createRequestGeneration());
  const [servers, setServers] = useState<ServerRecord[]>([]);
  const [diagnosticsMap, setDiagnosticsMap] = useState<Record<string, DiagnosticsRecord>>({});
  const [stats, setStats] = useState<DashboardStats | null>(null);
  const [tasks, setTasks] = useState<TaskRecord[]>([]);
  const [isRefreshing, setIsRefreshing] = useState(false);
  const [serversStatus, setServersStatus] = useState<'loading' | 'ready' | 'error'>('loading');
  const [serversError, setServersError] = useState<string | null>(null);

  const fetchData = async () => {
    const generation = requestGeneration.current.next();
    const isCurrent = () => requestGeneration.current.isCurrent(generation);

    setIsRefreshing(true);
    setServersError(null);
    try {
      const fetchedServers = await ListServers();
      if (!isCurrent()) return;

      const sList = (fetchedServers || []) as ServerRecord[];
      setServers(sList);
      setServersStatus('ready');

      try {
        const fetchedStats = await GetDashboardStats();
        if (!isCurrent()) return;
        setStats(fetchedStats as DashboardStats);
      } catch (err) {
        if (isCurrent()) console.error('Failed to fetch dashboard stats:', err);
      }
      if (!isCurrent()) return;

      try {
        const fetchedTasks = await ListTasks(50);
        if (!isCurrent()) return;
        setTasks((fetchedTasks || []) as TaskRecord[]);
      } catch (err) {
        if (isCurrent()) console.error('Failed to fetch tasks:', err);
      }
      if (!isCurrent()) return;

      // Fetch diagnostics for each server. A newer refresh invalidates this result set.
      const diagMap: Record<string, DiagnosticsRecord> = {};
      await Promise.all(
        sList.map(async (server) => {
          try {
            const diag = await GetDiagnostics(server.id);
            if (isCurrent() && diag && diag.server_id) {
              diagMap[server.id] = diag as DiagnosticsRecord;
            }
          } catch {
            // Diagnostics may not exist yet or the server may be unavailable.
          }
        })
      );
      if (isCurrent()) setDiagnosticsMap(diagMap);
    } catch (err) {
      if (isCurrent()) {
        console.error('Failed to fetch data:', err);
        setServersStatus('error');
        setServersError(err instanceof Error ? err.message : String(err));
      }
    } finally {
      // Only the latest request owns the shared loading indicator.
      if (isCurrent()) setIsRefreshing(false);
    }
  };

  useEffect(() => {
    const unCreated = EventsOn('task:created', (newTask: TaskRecord) => {
      setTasks((prev) => (prev.some((t) => t.id === newTask.id) ? prev : [newTask, ...prev]));
    });

    const unStarted = EventsOn('task:started', (startedTask: TaskRecord) => {
      setTasks((prev) =>
        prev.map((t) => (t.id === startedTask.id ? startedTask : t))
      );
    });

    const unPaused = EventsOn('task:paused', (pausedTask: TaskRecord) => {
      setTasks((prev) =>
        prev.map((t) => (t.id === pausedTask.id ? pausedTask : t))
      );
    });

    const unResumed = EventsOn('task:resumed', (resumedTask: TaskRecord) => {
      setTasks((prev) =>
        prev.map((t) => (t.id === resumedTask.id ? resumedTask : t))
      );
    });

    const unProgress = EventsOn('task:progress', (data: TaskProgressPayload) => {
      setTasks((prev) =>
        prev.map((t) =>
          t.id === data.task_id ? { ...t, current_step: data.step, progress: data.progress } : t
        )
      );
    });

    const unFinished = EventsOn('task:finished', (finishedTask: TaskRecord) => {
      setTasks((prev) =>
        prev.map((t) => (t.id === finishedTask.id ? finishedTask : t))
      );
      // Re-fetch servers and stats to update online status & diagnostics
      fetchData();
    });

    return () => {
      // Invalidate in-flight Wails calls so they cannot update state after unmount.
      requestGeneration.current.invalidate();
      if (typeof unCreated === 'function') unCreated();
      else EventsOff('task:created');

      if (typeof unStarted === 'function') unStarted();
      else EventsOff('task:started');

      if (typeof unPaused === 'function') unPaused();
      else EventsOff('task:paused');

      if (typeof unResumed === 'function') unResumed();
      else EventsOff('task:resumed');

      if (typeof unProgress === 'function') unProgress();
      else EventsOff('task:progress');

      if (typeof unFinished === 'function') unFinished();
      else EventsOff('task:finished');
    };
  }, []);

  return {
    servers,
    diagnosticsMap,
    stats,
    tasks,
    isRefreshing,
    serversStatus,
    serversError,
    fetchData,
  };
};