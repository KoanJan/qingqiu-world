import { useCallback, useEffect, useRef, useState } from 'react';
import { embeddingConfigApi } from '../services/api';
import { CLIENT_NOTIFICATION_TYPES, subscribeClientNotifications } from '../services/clientNotifications';
import type { EmbeddingSwitchStatus } from '../types';

const STATUS_FALLBACK_INTERVAL_MS = 15_000;

function isEmbeddingSwitchStatus(data: unknown): data is EmbeddingSwitchStatus {
  if (!data || typeof data !== 'object') return false;
  const status = data as Partial<EmbeddingSwitchStatus>;
  return typeof status.active_config_id === 'number' && typeof status.enumerating === 'boolean'
    && typeof status.total === 'number' && typeof status.completed === 'number';
}

// One status snapshot drives both the settings panel and the app's feature gates.
export function useEmbeddingSwitchStatus(enabled: boolean, panelVisible: boolean, refreshKey: number) {
  const [status, setStatus] = useState<EmbeddingSwitchStatus>();
  const [error, setError] = useState<unknown>();
  const latestRead = useRef<symbol | undefined>(undefined);

  const refresh = useCallback(async () => {
    const read = Symbol();
    latestRead.current = read;
    try {
      const response = await embeddingConfigApi.status();
      if (read === latestRead.current) {
        setStatus(response.data);
        setError(undefined);
      }
    } catch (err) {
      if (read === latestRead.current) setError(err);
    }
  }, []);

  useEffect(() => {
    if (!enabled) return;
    const unsubscribe = subscribeClientNotifications(notification => {
      if (notification.type === CLIENT_NOTIFICATION_TYPES.STREAM_RECONNECTED) {
        void refresh();
      } else if (notification.type === CLIENT_NOTIFICATION_TYPES.EMBEDDING_SWITCH_UPDATED && isEmbeddingSwitchStatus(notification.data)) {
        // A read started before this snapshot must not overwrite it on arrival.
        latestRead.current = undefined;
        setStatus(notification.data);
        setError(undefined);
      }
    });
    void refresh();
    return () => {
      unsubscribe();
      latestRead.current = undefined;
    };
  }, [enabled, refresh, refreshKey]);

  useEffect(() => {
    if (enabled && panelVisible) void refresh();
  }, [enabled, panelVisible, refresh]);

  // Keep recovering lost terminal frames after leaving the settings panel.
  const needsFallback = enabled && (panelVisible || !status?.active_config_id || !!status.task_id);
  useEffect(() => {
    if (!needsFallback) return;
    const timer = window.setInterval(() => void refresh(), STATUS_FALLBACK_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, [needsFallback, refresh]);

  return { status, error, refresh };
}
