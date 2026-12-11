import type { ReactNode } from 'react';

interface ListCardProps {
  title: string;
  description?: string;
  icon?: ReactNode;
  meta?: ReactNode;
  actions?: ReactNode;
  onClick?: () => void;
  dimmed?: boolean;
}

export default function ListCard({ title, description, icon, meta, actions, onClick, dimmed }: ListCardProps) {
  return (
    <div className="item-card list-card" data-dimmed={dimmed || undefined} data-clickable={!!onClick || undefined} onClick={onClick}>
      <div className="list-card-header">
        {icon}
        <div className="list-card-info">
          <div className="list-card-title" title={title}>{title}</div>
          <div className="list-card-description" title={description}>{description}</div>
        </div>
      </div>
      {(meta || actions) && (
        <div className="list-card-footer">
          {meta && <div className="list-card-meta">{meta}</div>}
          {actions}
        </div>
      )}
    </div>
  );
}
