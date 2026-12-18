import { useId, useLayoutEffect, useRef, useState, type ReactNode } from 'react';
import { Button, Form, Modal } from 'antd';
import type { FormInstance } from 'antd';
import { useTranslation } from 'react-i18next';

interface ConfigFormModalProps<T extends object> {
  title: string;
  open: boolean;
  form: FormInstance<T>;
  onFinish?: (values: T) => void | Promise<void>;
  onClose: () => void;
  okText: string;
  submitting?: boolean;
  destroyOnHidden?: boolean;
  children: ReactNode;
}

export default function ConfigFormModal<T extends object>({
  title, open, form, onFinish, onClose, okText, submitting = false, destroyOnHidden, children,
}: ConfigFormModalProps<T>) {
  const { t } = useTranslation();
  const formName = useId();
  const submitInFlight = useRef(false);
  const [saving, setSaving] = useState(false);
  const [scrollArea, setScrollArea] = useState<HTMLDivElement | null>(null);
  const [scrollEdges, setScrollEdges] = useState({ above: false, below: false });
  const pending = saving || submitting;

  useLayoutEffect(() => {
    if (!open || !scrollArea) return;

    const updateScrollEdges = () => {
      const { scrollTop, scrollHeight, clientHeight } = scrollArea;
      // scrollTop can be fractional even though element heights are rounded.
      const above = scrollTop > 1;
      const below = scrollHeight - clientHeight - scrollTop > 1;
      setScrollEdges(previous => previous.above === above && previous.below === below ? previous : { above, below });
    };

    const observer = new ResizeObserver(updateScrollEdges);
    observer.observe(scrollArea);
    const formElement = scrollArea.firstElementChild;
    if (formElement) observer.observe(formElement);
    scrollArea.addEventListener('scroll', updateScrollEdges, { passive: true });
    updateScrollEdges();

    return () => {
      observer.disconnect();
      scrollArea.removeEventListener('scroll', updateScrollEdges);
    };
  }, [open, scrollArea]);

  const handleFinish = async (values: T) => {
    if (!open || !onFinish || submitting || submitInFlight.current) return;
    submitInFlight.current = true;
    setSaving(true);
    try {
      await onFinish(values);
    } finally {
      submitInFlight.current = false;
      setSaving(false);
    }
  };

  const handleClose = () => {
    if (!submitting && !submitInFlight.current) onClose();
  };

  return (
    <Modal
      title={title}
      open={open}
      centered
      onOk={onFinish ? () => form.submit() : undefined}
      onCancel={handleClose}
      okText={okText}
      cancelText={t('common.cancel')}
      confirmLoading={pending}
      cancelButtonProps={{ disabled: pending }}
      destroyOnHidden={destroyOnHidden}
      classNames={{
        body: `config-form-modal-body${scrollEdges.above ? ' has-scroll-above' : ''}${scrollEdges.below ? ' has-scroll-below' : ''}`,
      }}
      styles={{
        container: {
          boxSizing: 'border-box',
          display: 'flex',
          flexDirection: 'column',
          height: 'min(560px, calc(100dvh - 32px))',
        },
        header: { flex: 'none' },
        footer: { flex: 'none' },
      }}
      footer={onFinish ? undefined : <Button onClick={handleClose} disabled={pending}>{t('common.close')}</Button>}
    >
      <div className="config-form-scroll-area" ref={setScrollArea}>
        <Form<T> form={form} name={formName} layout="vertical" onFinish={onFinish ? handleFinish : undefined}
          disabled={pending} scrollToFirstError={{ focus: true }} style={{ marginTop: 16 }}>
          {children}
        </Form>
      </div>
    </Modal>
  );
}
