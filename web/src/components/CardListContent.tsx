import type { ReactNode } from 'react';
import { useTranslation } from 'react-i18next';

export type ListLoadState = 'loading' | 'loaded' | 'failed';

interface CardListContentProps {
  loadState: ListLoadState;
  empty: boolean;
  emptyMessage: string;
  failureDetail?: string;
  children: ReactNode;
}

export default function CardListContent({ loadState, empty, emptyMessage, failureDetail, children }: CardListContentProps) {
  const { t } = useTranslation();

  if (loadState === 'loading') {
    return <div className="empty-state-text" role="status">{t('sidebar.loading')}</div>;
  }

  if (loadState === 'failed') {
    return (
      <div className="empty-state-text" role="alert">
        {t('messages.loadFailed')}
        {failureDetail && <pre className="list-load-error-detail">{failureDetail}</pre>}
      </div>
    );
  }

  return empty ? <div className="empty-state-text" role="status">{emptyMessage}</div> : children;
}
