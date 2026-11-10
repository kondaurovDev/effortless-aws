// Handlers
export { defineTable } from "./handlers/define-table"
export { defineStaticSite } from "./handlers/define-static-site"
export { defineQueue } from "./handlers/define-queue"
export { defineBucket } from "./handlers/define-bucket"
export { defineApi } from "./handlers/define-api"
export { defineCron } from "./handlers/define-cron"
export { defineSecret, secret, param, generateHex, generateBase64, generateUuid } from "./handlers/handler-options"
export { toSeconds } from "./handlers/handler-options"

// Types
export type { HttpRequest, HttpResponse, HttpMethod, ContentType } from "./handlers/shared"
export type { TableConfig, TableRecord, StreamView } from "./handlers/define-table"
export type { StaticSiteConfig, StaticSiteHandler, StaticSiteSeo } from "./handlers/define-static-site"
export type { QueueConfig, QueueMessage, QueuePollerConfig } from "./handlers/define-queue"
export type { BucketConfig, BucketEvent, BucketEntityConfig } from "./handlers/define-bucket"
export type { AuthOptions, ApiConfig, ApiHandler, ApiRoutes, CacheOptions } from "./handlers/define-api"
export type { CronConfig } from "./handlers/define-cron"

// Handler types — re-exported without internal generic C
import type { TableHandler as _TableHandler } from "./handlers/define-table"
import type { QueueHandler as _QueueHandler } from "./handlers/define-queue"
import type { BucketHandler as _BucketHandler } from "./handlers/define-bucket"
import type { CronHandler as _CronHandler } from "./handlers/define-cron"
export type TableHandler<T = Record<string, unknown>> = _TableHandler<T, any>
export type QueueHandler<T = unknown> = _QueueHandler<T, any>
export type BucketHandler<Entities extends Record<string, any> = {}> = _BucketHandler<any, Entities>
export type CronHandler = _CronHandler<any>
export type { Timezone } from "./handlers/timezone"
export type { TableClient, QueryParams, QueryByTagParams, SkCondition, UpdateActions, PutOptions } from "./runtime/table-client"
export type { BucketClient, BucketClientWithEntities, StoreEntityClient } from "./runtime/bucket-client"
export type { QueueClient, SendMessageInput } from "./runtime/queue-client"
export type { Duration, SecretRef, ParamRef, TableKey, TableItem, PutInput, ConfigHelpers, DefineSecretFn } from "./handlers/handler-options"
export type { StaticFiles, ResponseStream } from "./handlers/shared"

// Shared types
export type { LogLevel, Permission } from "./handlers/handler-options"
export type { AuthHelpers, CdnPolicyOptions } from "./handlers/auth"
