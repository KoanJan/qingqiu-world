import { useCallback, useEffect, useRef, useState } from 'react';
import { Alert, Button, Card, Form, Input, InputNumber, Progress, Space, Tag, Tooltip, Typography } from 'antd';
import { QuestionCircleOutlined, WarningOutlined } from '@ant-design/icons';
import { useTranslation } from 'react-i18next';
import CardActions, { CardActionButton, ConfigProbeAction } from './CardActions';
import CardListContent, { type ListLoadState } from './CardListContent';
import ConfigFormModal from './ConfigFormModal';
import ListCard from './ListCard';
import PanelDetail from './PanelDetail';
import { logger } from '../logger';
import type { EmbeddingConfig, EmbeddingSwitchStatus } from '../types';
import { embeddingConfigApi } from '../services/api';
import { CLIENT_NOTIFICATION_TYPES, subscribeClientNotifications } from '../services/clientNotifications';
import { confirmDelete } from '../utils/confirm';
import { maskApiKey } from '../utils/format';

type Fields = Pick<EmbeddingConfig, 'name' | 'base_url' | 'api_key' | 'model_id' | 'batch_size'> & {
  requested_dimensions?: number | null;
};

type RequestError = {
  message?: string;
  response?: { data?: { detail?: string; message?: string } };
};

function errorText(value: unknown): string {
  const error = value as RequestError;
  const body = error?.response?.data;
  return body?.detail || body?.message || error?.message || '';
}

function probeErrorText(config: EmbeddingConfig): string {
  const issue = config.probe_error;
  if (issue?.provider_status) {
    return [`HTTP ${issue.provider_status}`, issue.provider_body].filter(Boolean).join('\n');
  }
  return issue?.message ?? '';
}

interface EmbeddingConfigFormProps {
  active: boolean;
  status?: EmbeddingSwitchStatus;
  statusError?: unknown;
  refreshStatus: () => Promise<void>;
}

const EmbeddingConfigForm = ({ active, status, statusError, refreshStatus }: EmbeddingConfigFormProps) => {
  const { t } = useTranslation();
  const [form] = Form.useForm<Fields>();
  const [configs, setConfigs] = useState<EmbeddingConfig[]>();
  const [configError, setConfigError] = useState<string>();
  const [actionError, setActionError] = useState<{ title: string; detail: string }>();
  const [openConfigId, setOpenConfigId] = useState<number | null>(null);
  const [busy, setBusy] = useState(false);
  const latestConfigRead = useRef<symbol | undefined>(undefined);
  const openConfig = configs?.find(config => config.id === openConfigId);
  const frozen = openConfig?.frozen === true;
  const loadState: ListLoadState = configError !== undefined || statusError != null
    ? 'failed'
    : configs === undefined || status === undefined ? 'loading' : 'loaded';

  const loadConfigs = useCallback(async () => {
    const read = Symbol();
    latestConfigRead.current = read;
    try {
      const list = await embeddingConfigApi.list();
      if (read === latestConfigRead.current) {
        setConfigs(list.data);
        setConfigError(undefined);
      }
    } catch (error) {
      if (read !== latestConfigRead.current) return;
      logger.error('Failed to load embedding configurations', error);
      setConfigError(errorText(error));
    }
  }, []);

  useEffect(() => {
    if (!active) return;
    // Accepting a new task freezes its target. Publication can also change
    // the serving configuration while the switch task is still cleaning up.
    void loadConfigs();
    const unsubscribe = subscribeClientNotifications(notification => {
      if (notification.type === CLIENT_NOTIFICATION_TYPES.STREAM_RECONNECTED) void loadConfigs();
    });
    return () => {
      unsubscribe();
      latestConfigRead.current = undefined;
    };
  }, [active, loadConfigs, status?.active_config_id, status?.legacy_serving, status?.task_id]);

  const open = (config?: EmbeddingConfig) => {
    setActionError(undefined);
    form.resetFields();
    if (config) {
      form.setFieldsValue({
        name: config.name,
        model_id: config.model_id,
        base_url: config.base_url,
        api_key: config.frozen ? undefined : config.api_key,
        requested_dimensions: config.requested_dimensions || null,
        batch_size: config.batch_size,
      });
    } else {
      form.setFieldValue('batch_size', 1);
    }
    setOpenConfigId(config?.id ?? 0);
  };

  const close = () => {
    if (busy) return;
    setOpenConfigId(null);
    setActionError(undefined);
  };

  const perform = async (operation: () => Promise<unknown>) => {
    setBusy(true);
    setActionError(undefined);
    try {
      await operation();
    } catch (error) {
      setActionError({ title: t('embeddingConfig.operationFailed'), detail: errorText(error) });
    } finally {
      await Promise.all([loadConfigs(), refreshStatus()]);
      setBusy(false);
    }
  };

  const showProbeFailure = (config: EmbeddingConfig) => {
    const detail = probeErrorText(config);
    if (config.probe_status !== 3 && !detail) return false;
    setActionError({ title: t('embeddingConfig.probe3'), detail });
    return true;
  };

  const save = (values: Fields) => perform(async () => {
    if (openConfigId && frozen) {
      await embeddingConfigApi.updateBatchSize(openConfigId, values.batch_size);
      setOpenConfigId(null);
      return;
    }
    const payload = {
      name: values.name,
      base_url: values.base_url,
      api_key: values.api_key ?? '',
      model_id: values.model_id,
      requested_dimensions: values.requested_dimensions ?? undefined,
      batch_size: values.batch_size,
    };
    const { data } = openConfigId
      ? await embeddingConfigApi.update(openConfigId, payload)
      : await embeddingConfigApi.create(payload);
    setOpenConfigId(showProbeFailure(data) ? data.id : null);
  });

  const task = status?.task_id;
  const canCancel = status?.phase === 1 || status?.phase === 2;
  const canRetry = status?.phase === 2 || ((status?.phase === 3 || status?.phase === 4) && !!status?.error_message);
  const phaseText = status?.phase === 1
    ? t(status.enumerating ? 'embeddingConfig.scanning' : 'embeddingConfig.rebuilding')
    : t(`embeddingConfig.phase${status?.phase ?? 0}`);
  const candidate = configs?.find(config => config.id === status?.target_config_id);
  const activateLabel = t('embeddingConfig.activate');
  const actionAlert = actionError && <Alert title={actionError.title} type="error" description={actionError.detail && (
    <pre style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>{actionError.detail}</pre>
  )} />;

  return (
    <PanelDetail title={t('settings.embeddingConfig')} onAdd={() => open()} onAddDisabled={busy}>
      <Space orientation="vertical" size="middle" style={{ width: '100%' }}>
        {status?.active_config_id === 0 && <Alert title={t('embeddingConfig.noActive')} type="info" />}
        {status?.legacy_serving && <Alert title={t('embeddingConfig.legacyServing')} type="info" />}
        {openConfigId === null && actionAlert}
        {!!task && status && (
          <Card size="small" title={<Typography.Text ellipsis>{candidate?.name || candidate?.model_id || status.target_config_id} · {phaseText}</Typography.Text>}>
            <Space orientation="vertical" style={{ width: '100%' }}>
              {(status.phase === 1 || status.phase === 2) && (
                <Progress percent={status.total ? Math.round(status.completed / status.total * 100) : 0}
                  format={() => `${status.completed} / ${status.total}`} status={status.phase === 2 ? 'exception' : undefined} />
              )}
              {status.error_message && <Alert type="error" title={phaseText} description={
                <pre style={{ whiteSpace: 'pre-wrap', overflowWrap: 'anywhere' }}>
                  {status.error_status ? `HTTP ${status.error_status}\n` : ''}{status.error_message}
                </pre>
              } />}
              <Space wrap>
                {canRetry && <Button disabled={busy} onClick={() => void perform(() => embeddingConfigApi.control(task, 'retry'))}>{t('embeddingConfig.retry')}</Button>}
                {canCancel && <Button disabled={busy} onClick={() => void perform(() => embeddingConfigApi.control(task, 'cancel'))}>{t('embeddingConfig.cancelSwitch')}</Button>}
              </Space>
            </Space>
          </Card>
        )}
        <CardListContent loadState={loadState} empty={!configs?.length} emptyMessage={t('embeddingConfig.empty')}
          failureDetail={configError || errorText(statusError)}>
          <div className="card-list-grid">
            {configs?.map(config => {
              const active = config.id === status?.active_config_id;
              const legacy = active && status?.legacy_serving;
              const protectedConfig = active || config.id === status?.target_config_id;
              const probePassed = config.probe_status === 2;
              const probeFailed = config.probe_status === 3;
              const probeLabel = t(probeFailed ? 'embeddingConfig.probe3' : 'embeddingConfig.probe1');
              const probeDetail = probeErrorText(config);
              const activationUnavailable = task ? t('embeddingConfig.activationSwitchInProgress')
                : !probePassed ? t('embeddingConfig.activationRequiresProbe')
                : busy ? t('embeddingConfig.activationOperationInProgress') : undefined;
              const activationHintId = `embedding-activation-hint-${config.id}`;
              return (
                <ListCard
                  key={config.id}
                  title={config.name}
                  description={config.model_id}
                  meta={<>
                    {active && <Tag color="green">{t('embeddingConfig.active')}</Tag>}
                    {!probePassed && (
                      <Tooltip trigger={['hover', 'focus']} title={probeDetail ? (
                        <pre className="embedding-probe-error">{probeDetail}</pre>
                      ) : probeLabel}>
                        <Tag color={probeFailed ? 'red' : 'default'} role="img" aria-label={probeLabel} tabIndex={0}>
                          {probeFailed ? <WarningOutlined aria-hidden /> : <QuestionCircleOutlined aria-hidden />}
                        </Tag>
                      </Tooltip>
                    )}
                  </>}
                  actions={(
                    <CardActions
                      disabled={busy}
                      onEdit={() => open(config)}
                      onDelete={protectedConfig ? undefined : () => confirmDelete({
                        title: t('embeddingConfig.confirmDeleteTitle'),
                        content: t('embeddingConfig.deleteConfirm', { name: config.name || config.model_id }),
                        okText: t('common.delete'),
                        cancelText: t('common.cancel'),
                        onOk: () => perform(() => embeddingConfigApi.delete(config.id)),
                      })}
                    >
                      {(!active || legacy) && <>
                        {activationUnavailable && <span id={activationHintId} hidden>{activationUnavailable}</span>}
                        <Tooltip title={activationUnavailable ?? activateLabel} trigger={['hover', 'focus']}>
                          <span>
                            <CardActionButton label={activateLabel} kind="letter"
                              aria-disabled={activationUnavailable ? true : undefined}
                              aria-describedby={activationUnavailable ? activationHintId : undefined}
                              onClick={() => {
                                if (activationUnavailable) return;
                                void perform(() => embeddingConfigApi.activate(config.id));
                              }}>A</CardActionButton>
                          </span>
                        </Tooltip>
                      </>}
                      <ConfigProbeAction label={t('embeddingConfig.retest')} disabled={busy}
                        onClick={() => void perform(async () => {
                          const { data } = await embeddingConfigApi.probe(config.id);
                          showProbeFailure(data);
                        })} />
                    </CardActions>
                  )}
                />
              );
            })}
          </div>
        </CardListContent>
        <ConfigFormModal form={form} open={openConfigId !== null}
          title={t(openConfigId ? 'embeddingConfig.edit' : 'embeddingConfig.create')}
          onClose={close} onFinish={save} submitting={busy}
          okText={t(openConfigId ? 'common.update' : 'common.create')}>
          {openConfigId !== null && actionAlert}
          <Form.Item name="name" label={t('embeddingConfig.name')}
            rules={frozen ? undefined : [{ required: true, whitespace: true, message: t('embeddingConfig.namePlaceholder') }]}>
            <Input readOnly={frozen} placeholder={t('embeddingConfig.namePlaceholder')} />
          </Form.Item>
          <Form.Item name="model_id" label={t('embeddingConfig.modelId')} rules={frozen ? undefined : [{ required: true, whitespace: true }]}>
            <Input readOnly={frozen} placeholder={t('embeddingConfig.modelIdPlaceholder')} />
          </Form.Item>
          <Form.Item name="base_url" label={t('embeddingConfig.baseUrl')} rules={frozen ? undefined : [{ required: true, whitespace: true }]}>
            <Input readOnly={frozen} placeholder={t('embeddingConfig.baseUrlPlaceholder')} />
          </Form.Item>
          {frozen ? (
            <Form.Item label={t('embeddingConfig.apiKey')} htmlFor="embedding-api-key-preview">
              <Input id="embedding-api-key-preview" readOnly value={openConfig.api_key ? maskApiKey(openConfig.api_key) : ''} />
            </Form.Item>
          ) : (
            <Form.Item name="api_key" label={t('embeddingConfig.apiKey')}><Input.Password /></Form.Item>
          )}
          <Form.Item name="requested_dimensions" label={t('embeddingConfig.requestedDimensions')}>
            <InputNumber min={1} precision={0} readOnly={frozen} controls={!frozen} />
          </Form.Item>
          {openConfig && openConfig.embedding_dimension > 0 && (
            <Form.Item label={t('embeddingConfig.actualDimensions')} htmlFor="embedding-actual-dimensions">
              <Input id="embedding-actual-dimensions" readOnly value={openConfig.embedding_dimension} />
            </Form.Item>
          )}
          <Form.Item name="batch_size" label={t('embeddingConfig.batchSize')} extra={t('embeddingConfig.batchSizeHelp')}
            rules={[{ type: 'integer', min: 1, required: true, message: t('embeddingConfig.batchSizeRequired') }]}>
            <InputNumber min={1} precision={0} />
          </Form.Item>
        </ConfigFormModal>
      </Space>
    </PanelDetail>
  );
};

export default EmbeddingConfigForm;
