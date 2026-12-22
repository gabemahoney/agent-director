/**
 * Public entry point for agent-director.
 */
export { Client } from "./client.js";

// Standalone discovery surface (SR-4.3).  Same SR-1 → SR-2.3 pipeline as
// Client.create(); resolves with { path, version } or rejects with the same
// four typed errors.
export { resolveSystemBinary } from "./client.js";
export type {
  ResolveSystemBinaryResult,
  ResolveSystemBinaryOptions,
} from "./client.js";

// Version-floor constants (SR-4.5 / SR-5).
export {
  MIN_BINARY_VERSION,
  DEV_SENTINEL_VERSION,
} from "./internal/constants.js";

// Error classes and factory.
export {
  AgentDirectorError,
  ErrClientClosed,
  ErrBunVersionTooOld,
  // System-install discovery errors (b.ue3 / SR-3 / SR-4.4).
  ErrSystemInstallNotFound,
  ErrSystemInstallTooOld,
  ErrSystemInstallUnreachable,
  ErrCallerCwdUnreachable, // b.cot — fail-fast when caller's cwd is unreachable
  ErrSystemInstallDisappeared, // b.xht — binary gone at verb-dispatch after valid construction
  // Subprocess-pipeline TS-only errors (SRD Epic A SR-2.3/SR-4.3/SR-5.4/SR-6.5).
  ErrConsumerSignal,
  ErrCallTimeout,
  ErrUnknownErrorName,
  errorFromEnvelope,
  // Catalog-derived subclasses from pkg/api/errnames/catalog.json.
  ErrCwdMissing,
  ErrCwdNotAPath,
  ErrCwdNotFound,
  ErrCwdNotADirectory,
  ErrRelayModeInvalid,
  ErrSpawnDeniedFlag,
  ErrReservedEnvKey,
  ErrExperimentalAgentDisabled,
  ErrAgentCapabilityUnsupported,
  ErrModelMissing,
  ErrAgentSettingRefused,
  ErrHostCredentialMissing,
  ErrPermissionRulesRefused,
  ErrLaunchGuardRefused,
  ErrAgentMissing,
  ErrAgentInvalid,
  ErrAgentArgsMismatch,
  ErrPermissionsUnsupported,
  ErrInstanceIdCollision,
  ErrTmuxSessionNameEmpty,
  ErrTmuxSessionNameInvalid,
  ErrTmuxSessionNameTooLong,
  ErrSpawnNotFound,
  ErrTmuxNotAvailable,
  ErrTmuxSessionCreate,
  ErrTmuxSendKeys,
  ErrTmuxCaptureFailed,
  ErrTmuxUnresponsive,
  ErrTmuxSessionConflict,
  ErrTmuxKillFailed,
  ErrSpawnNotInteractive,
  ErrRowChanged,
  ErrSubmissionUnconfirmed,
  ErrDeliveryUnsupported,
  ErrDeliveryMissing,
  ErrCantSend,
  ErrSendAcceptedForceFailed,
  ErrSendKeysWhileRelayed,
  ErrSpawnNotPausable,
  ErrPauseTimeout,
  ErrListInvalidLabel,
  ErrTemplateNameUnsafe,
  ErrTemplateNotFound,
  ErrTemplateUnreadable,
  ErrTemplateMalformed,
  ErrTemplateExists,
  ErrTemplateAgentMissing,
  ErrProbeUnsupported,
  ErrSpawnNotResumable,
  ErrResumeFromMismatch,
  ErrSessionInUse,
  ErrNoSessionId,
  ErrJsonlMissing,
  ErrJsonlNeverWritten,
  ErrRelayModeOff,
  ErrRelayFallenBack,
  ErrPaneChanged,
  ErrPaneAnswerInProgress,
  ErrClaimTooSoon,
  ErrDialogMaybeOpen,
  ErrCodexTurnErrored,
  ErrInvalidDecision,
  ErrNoOpenPermissionRequest,
  ErrAlreadyDecided,
  ErrPermissionRequestNotFound,
  ErrAmbiguousRequest,
  ErrStoreBusy,
  ErrMissingRequestToken,
  ErrInvalidFlags,
  ErrInvalidNotes,
  ErrTooManyIds,
  ErrConfigMalformed,
  ErrStoreOpen,
  ErrSchemaMismatch,
  ErrSchemaMigrationRequired,
  ErrOldLayout,
  ErrUnknownVerb,
  ErrJSONMarshal,
  ErrTrailWrite,
  ErrInternal,
} from "./errors.js";

// Companion types for the new discovery errors (SR-4.4).
export type { CheckedLocation, UnreachableReason } from "./errors.js";

// Shared types and options.
export type { ClientOptions, Logger } from "./types.js";

// Shared sub-shapes.
export type {
  VerbSummary,
  PermissionRequestInfo,
  OutstandingPrompt,
  PromptMarker,
  FamilyPrompt,
  ListRow,
  Delivery,
  RequestDelivery,
  PaneAnswer,
  ProvenGoneHow,
  IdleScreenAvailability,
  ProcessLiveness,
  Confirmation,
  Confirmations,
  ConfirmationStatus,
  ConfirmationSource,
  ConfirmationReason,
} from "./types.js";

// err_details shapes (b.146 rule 15), the values of AgentDirectorError.errDetails.
export type {
  TooManyIdsDetails,
  InvalidNotesDetails,
  RowChangedDetails,
  PauseTimeoutDetails,
  RelayFallenBackDetails,
  OpenRequestFacts,
  PaneAnswerInProgressDetails,
  ClaimTooSoonDetails,
  PaneChangedDetails,
  PaneKeySentDetails,
  SubmissionUnconfirmedDetails,
  DialogMaybeOpenDetails,
  CantSendDetails,
  SendAcceptedForceFailedDetails,
  NotPausableDetails,
  NotResumableDetails,
  ResumeFromDetails,
  ResumeFromMismatchDetails,
  LaunchPreparationDetails,
  SessionInUseDetails,
} from "./types.js";

// Verb Params / Result interfaces.
export type {
  SpawnParams, SpawnResult,
  StatusParams, StatusResult, ContextReading,
  GetParams, GetResult, PriorSession,
  GetManyParams, GetManyResult,
  SendKeysParams, SendKeysResult,
  ReadPaneParams, ReadPaneResult,
  KillParams, KillResult,
  DecideParams, DecideResult,
  GetPermissionParams, GetPermissionResult,
  RecordPaneAnswerParams, RecordPaneAnswerResult,
  SetNotesParams, SetNotesResult,
  ResumeParams, ResumeResult,
  FindMissingParams, FindMissingResult,
  SweepParams, SweepResult, SweepCheck, UnownedSession,
  ExpireParams, ExpireResult,
  MakeTemplateParams, MakeTemplateResult,
  ListParams, ListResult,
  ListSubagentsParams, ListSubagentsResult, SubagentRecord,
  PauseParams, PauseResult,
  ForceDeliveryParams, ForceDeliveryResult, ForceResult, ForceOutcome, ForceReason,
  GetForceParams, GetForceResult,
  GetDeliveryParams, GetDeliveryResult, DeliveryResult, DeliveryWait, DeliveryPair, Lookup,
  AgentDefaultParams, SendMode, DeliverySetting,
  AgentDefaults, DeliveryFacts, DeliveryCapabilities, DeliveryModeLimits,
  ForceCapability, ForceStateCapability, ConfirmFromTranscriptsCapability,
  VersionParams, VersionResult,
} from "./types.js";
