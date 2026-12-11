import React, { useCallback, useEffect, useRef, useState } from 'react';
import { Button, Modal, Form, Upload, message, Tag } from 'antd';
import { UploadOutlined, ReloadOutlined } from '@ant-design/icons';
import type { UploadFile } from 'antd';
import { useTranslation } from 'react-i18next';
import CardActions, { CardActionButton } from './CardActions';
import CardListContent, { type ListLoadState } from './CardListContent';
import ListCard from './ListCard';
import { confirmDelete } from '../utils/confirm';
import { experienceSourceLabel, experienceStatusInfo, experienceDisplayTitle } from '../utils/experience';
import { logger } from '../logger';
import type { PublicExperience } from '../types';
import {
  PUBLIC_EXPERIENCE_STATUS_GENERATING,
  PUBLIC_EXPERIENCE_STATUS_ERROR,
} from '../types';
import { publicExperienceApi } from '../services/api';
import { subscribeClientNotifications, CLIENT_NOTIFICATION_TYPES } from '../services/clientNotifications';

interface PublicExperienceListProps {
  active: boolean;
  showIngest?: boolean;
  onIngestClose?: () => void;
  onSelectExp?: (exp: PublicExperience) => void;
}

const FALLBACK_INTERVAL_MS = 5 * 60 * 1000;

const PublicExperienceList: React.FC<PublicExperienceListProps> = ({ active, showIngest, onIngestClose, onSelectExp }) => {
  const { t } = useTranslation();
  const [experiences, setExperiences] = useState<PublicExperience[]>([]);
  const [loadState, setLoadState] = useState<ListLoadState>('loading');
  const [ingestVisible, setIngestVisible] = useState(false);
  const [ingesting, setIngesting] = useState(false);
  const [redistillingId, setRedistillingId] = useState<number | null>(null);
  const [ingestForm] = Form.useForm();
  const [fileContent, setFileContent] = useState<string | null>(null);
  const [fileName, setFileName] = useState<string | null>(null);
  const latestEventIdRef = useRef(0);
  const dirtyRef = useRef(false);
  const requestRef = useRef(0);
  const loadedRef = useRef(false);

  // Background refreshes keep the current view while the request is pending.
  const loadExperiences = useCallback(async (silent = false) => {
    const requestID = ++requestRef.current;
    if (!silent) setLoadState('loading');
    try {
      const res = await publicExperienceApi.list();
      if (requestID !== requestRef.current) return;
      setExperiences(res.data);
      setLoadState('loaded');
    } catch (error) {
      if (requestID !== requestRef.current) return;
      logger.error('Failed to load public experiences', error);
      setLoadState('failed');
    }
  }, []);

  useEffect(() => {
    return subscribeClientNotifications((notification) => {
      if (notification.type === CLIENT_NOTIFICATION_TYPES.STREAM_RECONNECTED) {
        latestEventIdRef.current = 0;
        dirtyRef.current = true;
        if (active) {
          dirtyRef.current = false;
          void loadExperiences(true);
        }
        return;
      }
      if (notification.type !== CLIENT_NOTIFICATION_TYPES.PUBLIC_EXPERIENCE_UPDATED && notification.type !== CLIENT_NOTIFICATION_TYPES.PUBLIC_EXPERIENCE_DELETED) return;
      if (typeof notification.id === 'number') {
        if (notification.id <= latestEventIdRef.current) return;
        latestEventIdRef.current = notification.id;
      }
      dirtyRef.current = true;
      if (active) {
        dirtyRef.current = false;
        void loadExperiences(true);
      }
    });
  }, [active, loadExperiences]);

  useEffect(() => {
    if (!active) return;
    if (!loadedRef.current || dirtyRef.current) {
      loadedRef.current = true;
      dirtyRef.current = false;
      void loadExperiences(true);
    }
    const timer = window.setInterval(() => void loadExperiences(true), FALLBACK_INTERVAL_MS);
    return () => window.clearInterval(timer);
  }, [active, loadExperiences]);

  useEffect(() => {
    if (showIngest) {
      setIngestVisible(true);
    }
  }, [showIngest]);

  const closeIngest = () => {
    setIngestVisible(false);
    ingestForm.resetFields();
    setFileContent(null);
    setFileName(null);
    onIngestClose?.();
  };

  const handleDelete = async (id: number) => {
    confirmDelete({
      title: t('publicExperience.confirmDeleteTitle'),
      content: t('publicExperience.confirmDelete'),
      okText: t('common.delete'),
      cancelText: t('common.cancel'),
      onOk: async () => {
        try {
          await publicExperienceApi.delete(id);
          setExperiences(prev => prev.filter(e => e.id !== id));
          message.success(t('publicExperience.deleteSuccess'));
        } catch {
          message.error(t('publicExperience.deleteFailed'));
        }
      },
    });
  };

  const handleFileChange = (info: { fileList: UploadFile[] }) => {
    const file = info.fileList[0]?.originFileObj;
    if (!file) {
      setFileContent(null);
      setFileName(null);
      return;
    }
    const reader = new FileReader();
    reader.onload = () => {
      setFileName(file.name);
      setFileContent(reader.result as string);
    };
    reader.onerror = () => {
      message.error(t('publicExperience.readFileError'));
    };
    reader.readAsText(file);
  };

  const handleIngest = async () => {
    if (!fileContent || !fileName) return;

    setIngesting(true);
    try {
      await publicExperienceApi.ingest({
        file_name: fileName,
        raw_content: fileContent,
      });
      closeIngest();
      message.success(t('publicExperience.ingestSuccess'));
      // Refresh list so the newly pre-written Generating record shows up.
      loadExperiences();
    } catch {
      message.error(t('publicExperience.ingestFailed'));
    } finally {
      setIngesting(false);
    }
  };

  const handleRedistill = async (e: React.MouseEvent, id: number) => {
    e.stopPropagation();
    setRedistillingId(id);
    try {
      await publicExperienceApi.redistill(id);
      message.success(t('publicExperience.redistillSuccess'));
      loadExperiences();
    } catch {
      message.error(t('publicExperience.redistillFailed'));
    } finally {
      setRedistillingId(null);
    }
  };

  const sourceLabel = (sourceType: number) =>
    experienceSourceLabel(sourceType, t);

  // Render a status tag for non-Active experiences. Active records show no tag
  // (the normal case) to avoid visual noise.
  const renderStatusTag = (status: number) => {
    const info = experienceStatusInfo(status, t);
    if (!info) return null;
    return <Tag color={info.color}>{info.label}</Tag>;
  };

  // Dynamic title: for non-Active statuses, prepend/append status text around
  // the placeholder title (derived from the uploaded skill). For Active, show
  // the LLM-generated title as-is.
  const displayTitle = (exp: PublicExperience): string =>
    experienceDisplayTitle(exp, t);

  return (
    <>
      <div>
        <CardListContent loadState={loadState} empty={experiences.length === 0} emptyMessage={t('publicExperience.noData')}>
          <div className="card-list-grid">
            {experiences.map(exp => {
              const isGenerating = exp.status === PUBLIC_EXPERIENCE_STATUS_GENERATING;
              const isError = exp.status === PUBLIC_EXPERIENCE_STATUS_ERROR;
              return (
                <ListCard
                  key={exp.id}
                  title={displayTitle(exp)}
                  description={exp.description}
                  dimmed={isGenerating}
                  onClick={!isGenerating && onSelectExp ? () => onSelectExp(exp) : undefined}
                  meta={<>
                    {renderStatusTag(exp.status)}
                    <span className="list-card-meta-note">
                      {sourceLabel(exp.source_type)} · {new Date(exp.created_at).toLocaleDateString()}
                    </span>
                  </>}
                  actions={(
                    <CardActions onDelete={(e) => { e.stopPropagation(); handleDelete(exp.id); }}>
                      {isError && (
                        <CardActionButton
                          label={t('publicExperience.redistill')}
                          onClick={(e) => handleRedistill(e, exp.id)}
                          disabled={redistillingId === exp.id}
                        >
                          <ReloadOutlined spin={redistillingId === exp.id} aria-hidden />
                        </CardActionButton>
                      )}
                    </CardActions>
                  )}
                />
              );
            })}
          </div>
        </CardListContent>
      </div>

      <Modal
        title={t('publicExperience.ingest')}
        open={ingestVisible}
        width={700}
        onCancel={closeIngest}
        onOk={handleIngest}
        confirmLoading={ingesting}
        okText={t('common.confirm')}
        cancelText={t('common.cancel')}
      >
        <Form
          form={ingestForm}
          layout="vertical"
          style={{ marginTop: '16px' }}
        >
          <Form.Item
            name="file"
            label={t('publicExperience.skillFile')}
            rules={[{ required: true, message: t('publicExperience.skillFileRequired') }]}
            valuePropName="fileList"
            getValueFromEvent={e => e?.fileList}
          >
            <Upload
              accept=".md"
              maxCount={1}
              beforeUpload={() => false}
              onChange={handleFileChange}
            >
              <Button icon={<UploadOutlined />}>{t('publicExperience.uploadHint')}</Button>
            </Upload>
          </Form.Item>

          {fileContent && (
            <Form.Item label={t('publicExperience.preview')}>
              <div style={{
                maxHeight: 300,
                overflow: 'auto',
                border: '1px solid var(--color-border)',
                borderRadius: 6,
                padding: '12px 16px',
                background: 'var(--color-bg-secondary)',
              }}>
                <pre style={{
                  margin: 0,
                  fontFamily: 'monospace',
                  fontSize: 12,
                  lineHeight: 1.5,
                  whiteSpace: 'pre-wrap',
                  wordBreak: 'break-word',
                }}>
                  {fileContent}
                </pre>
              </div>
            </Form.Item>
          )}
        </Form>
      </Modal>
    </>
  );
};

export default PublicExperienceList;
