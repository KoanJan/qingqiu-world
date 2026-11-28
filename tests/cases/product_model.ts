/**
 * Product numeric enums mirrored from server/internal/model.
 *
 * These values are part of the persisted product contract. Cases compare them
 * against database rows, so every test module imports this single copy instead
 * of redeclaring local literals.
 */
export const PersonType = {
  AI: 1,
  HUMAN: 2,
} as const;

export const InteractionType = {
  RESPONSE: 2,
} as const;

export const EventType = {
  MESSAGE: 1,
  WORK_COMPLETED: 4,
  ALARM: 6,
  ALARM_CANCELLED: 13,
} as const;

export const ActionType = {
  CHAT: 14,
  CREATE_ALARM: 4,
  CANCEL_ALARM: 13,
} as const;

export const ActionStatus = {
  IN_PROGRESS: 1,
} as const;

export const ActionEffectType = {
  MESSAGE: 2,
  ALARM: 3,
  SELF_HELD_EVENT: 5,
  ALARM_CANCELLATION: 10,
} as const;

export const WorkStatus = {
  RUNNING: 0,
} as const;

export const AlarmStatus = {
  PENDING: 0,
  TRIGGERED: 1,
  CANCELLED: -1,
} as const;

export const DocumentStatus = {
  READY: 2,
  FAILED: 3,
} as const;

export const AlarmCancellationOutcome = {
  SUCCEEDED: 1,
  ALREADY_CANCELLED: 2,
  ALREADY_TRIGGERED: 3,
  FAILED: 4,
} as const;
