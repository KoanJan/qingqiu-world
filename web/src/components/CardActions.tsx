import type { ComponentPropsWithRef, MouseEvent, ReactNode } from 'react';
import { EditOutlined, DeleteOutlined } from '@ant-design/icons';
import { Tooltip } from 'antd';
import { useTranslation } from 'react-i18next';

interface CardActionButtonProps extends Omit<ComponentPropsWithRef<'button'>, 'aria-label' | 'className' | 'type'> {
  label: string;
  kind?: 'delete' | 'letter';
}

export function CardActionButton({ label, kind, ...props }: CardActionButtonProps) {
  const className = kind ? `item-card-action-btn item-card-action-${kind}` : 'item-card-action-btn';
  return <button {...props} type="button" className={className} aria-label={label} />;
}

export function ConfigProbeAction({ label, disabled, onClick }: {
  label: string;
  disabled?: boolean;
  onClick: () => void;
}) {
  return (
    <Tooltip title={label} trigger={['hover', 'focus']}>
      <CardActionButton label={label} disabled={disabled} onClick={(event) => {
        event.stopPropagation();
        onClick();
      }}>↻</CardActionButton>
    </Tooltip>
  );
}

interface CardActionsProps {
  /** Edit button click handler. If omitted, the edit button is hidden. */
  onEdit?: (e: MouseEvent) => void;
  /** Delete button click handler. If omitted, the delete button is hidden. */
  onDelete?: (e: MouseEvent) => void;
  disabled?: boolean;
  /** Optional extra action buttons rendered before edit/delete. */
  children?: ReactNode;
}

export default function CardActions({ onEdit, onDelete, disabled, children }: CardActionsProps) {
  const { t } = useTranslation();
  return (
    <div className="item-card-actions">
      {children}
      {onEdit && (
        <CardActionButton label={t('common.edit')} onClick={onEdit} disabled={disabled}>
          <EditOutlined aria-hidden />
        </CardActionButton>
      )}
      {onDelete && (
        <CardActionButton label={t('common.delete')} kind="delete" onClick={onDelete} disabled={disabled}>
          <DeleteOutlined aria-hidden />
        </CardActionButton>
      )}
    </div>
  );
}
