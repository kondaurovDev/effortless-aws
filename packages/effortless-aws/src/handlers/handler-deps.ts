import type { TableHandler } from "./define-table";
import type { BucketHandler } from "./define-bucket";
import type { QueueHandler } from "./define-queue";
import type { TableClient } from "../runtime/table-client";
import type { BucketClient, BucketClientWithEntities } from "../runtime/bucket-client";
import type { QueueClient } from "../runtime/queue-client";

/** Dep value types supported by the deps declaration */
export type AnyDepHandler = TableHandler<any, any> | BucketHandler<any, any> | QueueHandler<any, any>;

/** Maps a deps declaration to resolved runtime client types */
export type ResolveDeps<D> = {
  [K in keyof D]: D[K] extends TableHandler<infer T> ? TableClient<T>
    : D[K] extends BucketHandler<any, infer E> ? ({} extends E ? BucketClient : BucketClientWithEntities<E>)
    : D[K] extends QueueHandler<infer T> ? QueueClient<T>
    : never;
};
