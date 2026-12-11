import React, { useCallback, useEffect, useState } from 'react';
import { Form, Input, message, Tag } from 'antd';
import { useTranslation } from 'react-i18next';
import CardActions from './CardActions';
import CardListContent, { type ListLoadState } from './CardListContent';
import type { KnowledgeBase } from '../types';
import { KB_EMBEDDING_REBUILD_REQUIRED } from '../types';
import { kbApi } from '../services/api';
import { logger } from '../logger';
import { confirmDelete } from '../utils/confirm';
import ConfigIcon from './ConfigIcon';
import ConfigFormModal from './ConfigFormModal';
import ListCard from './ListCard';

interface KnowledgeBaseListProps {
  onSelectKB?: (kb: KnowledgeBase) => void;
  showCreate?: boolean;
  onCreateClose?: () => void;
}

const STATUS_MAP: Record<number, { color: string; labelKey: string }> = {
  0: { color: 'default', labelKey: 'kb.indexTypeFlat' },
  1: { color: 'processing', labelKey: 'kb.indexTypeSwitching' },
  2: { color: 'success', labelKey: 'kb.indexTypeHNSW' },
};

const KnowledgeBaseList: React.FC<KnowledgeBaseListProps> = ({ onSelectKB, showCreate, onCreateClose }) => {
  const { t } = useTranslation();
  const [kbs, setKBs] = useState<KnowledgeBase[]>([]);
  const [loadState, setLoadState] = useState<ListLoadState>('loading');
  const [modalVisible, setModalVisible] = useState(false);
  const [editModalVisible, setEditModalVisible] = useState(false);
  const [editingKB, setEditingKB] = useState<KnowledgeBase | null>(null);
  const [form] = Form.useForm();
  const [editForm] = Form.useForm();

  const loadKBs = useCallback(async () => {
    try {
      const response = await kbApi.list();
      setKBs(response.data);
      setLoadState('loaded');
    } catch (error) {
      logger.error('Failed to load knowledge bases', error);
      setLoadState('failed');
    }
  }, []);

  useEffect(() => {
    loadKBs();
  }, [loadKBs]);

  useEffect(() => {
    if (showCreate) {
      setModalVisible(true);
    }
  }, [showCreate]);

  const handleModalClose = () => {
    setModalVisible(false);
    form.resetFields();
    onCreateClose?.();
  };

  const handleEditClose = () => {
    setEditModalVisible(false);
    editForm.resetFields();
    setEditingKB(null);
  };

  const handleCreate = async (values: Record<string, unknown>) => {
    try {
      const response = await kbApi.create(values as Partial<KnowledgeBase>);
      setKBs([response.data, ...kbs]);
      handleModalClose();
      message.success(t('kb.createSuccess'));
    } catch (error) {
      logger.error('Failed to create knowledge base:', error);
      message.error(t('kb.createFailed'));
    }
  };

  const handleUpdate = async (values: Record<string, unknown>) => {
    if (!editingKB) return;
    try {
      const response = await kbApi.update(editingKB.id, values as Partial<KnowledgeBase>);
      const index = kbs.findIndex(kb => kb.id === editingKB.id);
      if (index !== -1) {
        const newKBs = [...kbs];
        newKBs[index] = response.data;
        setKBs(newKBs);
      }
      handleEditClose();
      message.success(t('kb.updateSuccess'));
    } catch (error) {
      logger.error('Failed to update knowledge base:', error);
      message.error(t('kb.updateFailed'));
    }
  };

  const handleDelete = async (kbId: number, e: React.MouseEvent) => {
    e.stopPropagation();
    confirmDelete({
      title: t('kb.confirmDeleteTitle'),
      content: t('kb.confirmDelete'),
      okText: t('common.delete'),
      cancelText: t('common.cancel'),
      onOk: async () => {
        try {
          await kbApi.delete(kbId);
          setKBs(kbs.filter(kb => kb.id !== kbId));
          message.success(t('kb.deleteSuccess'));
        } catch (error) {
          logger.error('Failed to delete knowledge base:', error);
          message.error(t('kb.deleteFailed'));
        }
      },
    });
  };

  const handleEdit = (kb: KnowledgeBase) => {
    setEditingKB(kb);
    editForm.setFieldsValue({
      name: kb.name,
      description: kb.description,
    });
    setEditModalVisible(true);
  };

  const renderFormFields = (currentKB?: KnowledgeBase | null) => (
    <>
      <Form.Item
        label={t('kb.name')}
        name="name"
        rules={[{ required: true, message: t('kb.namePlaceholder') }]}
      >
        <Input placeholder={t('kb.namePlaceholder')} />
      </Form.Item>
      <Form.Item label={t('kb.description')} name="description">
        <Input.TextArea placeholder={t('kb.descriptionPlaceholder')} rows={2} />
      </Form.Item>
      {currentKB && (
        <div style={{ marginBottom: 16 }}>
          <div style={{ fontSize: 13, color: 'var(--color-text-secondary)', marginBottom: 4 }}>
            {t('kb.indexType')}
          </div>
          <Tag color={STATUS_MAP[currentKB.index_type]?.color || 'default'}>
            {t(STATUS_MAP[currentKB.index_type]?.labelKey || String(currentKB.index_type))}
          </Tag>
          <span style={{ marginLeft: 12, fontSize: 13, color: 'var(--color-text-secondary)' }}>
            {t('kb.docCount', { count: currentKB.document_count })} · {t('kb.vectorCount', { count: currentKB.vector_count })}
          </span>
        </div>
      )}
    </>
  );

  return (
    <>
      <div>
        <CardListContent loadState={loadState} empty={kbs.length === 0} emptyMessage={t('kb.noKB')}>
          <div className="card-list-grid">
            {kbs.map(kb => (
              <ListCard
                key={kb.id}
                title={kb.name}
                description={kb.description || t('kb.noDescription')}
                icon={<ConfigIcon type="kb" />}
                onClick={onSelectKB && (() => onSelectKB(kb))}
                meta={<>
                  {kb.embedding_rebuild_status === KB_EMBEDDING_REBUILD_REQUIRED ? (
                    <Tag color="warning" style={{ fontSize: 11 }}>{t('kb.vectorRebuildRequired')}</Tag>
                  ) : (
                    <Tag color={STATUS_MAP[kb.index_type]?.color || 'default'} style={{ fontSize: 11 }}>
                      {t(STATUS_MAP[kb.index_type]?.labelKey || String(kb.index_type))}
                    </Tag>
                  )}
                  <span className="list-card-meta-note">{t('kb.docCount', { count: kb.document_count })}</span>
                </>}
                actions={(
                  <CardActions
                    onEdit={(e) => { e.stopPropagation(); handleEdit(kb); }}
                    onDelete={(e) => handleDelete(kb.id, e)}
                  />
                )}
              />
            ))}
          </div>
        </CardListContent>
      </div>

      <ConfigFormModal
        title={t('kb.create')}
        open={modalVisible}
        form={form}
        onFinish={handleCreate}
        onClose={handleModalClose}
        okText={t('common.create')}
      >
        {renderFormFields()}
      </ConfigFormModal>

      <ConfigFormModal
        title={t('kb.edit')}
        open={editModalVisible}
        form={editForm}
        onFinish={handleUpdate}
        onClose={handleEditClose}
        okText={t('common.update')}
      >
        {renderFormFields(editingKB)}
      </ConfigFormModal>
    </>
  );
};

export default KnowledgeBaseList;
