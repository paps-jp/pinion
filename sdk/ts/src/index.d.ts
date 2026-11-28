// SPDX-License-Identifier: MIT OR Apache-2.0
// Types of the Pinion SDK for Node.js (the package is plain ESM JavaScript).

import type { IncomingMessage, ServerResponse } from "node:http";
import type { Http2Server, ServerHttp2Stream, IncomingHttpHeaders } from "node:http2";

export interface WriteRequest {
  operation: string;
  bucket: string;
  key: string;
  /** -1 when unknown (multipart). */
  size: number;
  contentType: string;
  metadata: Record<string, string>;
  tags: Record<string, string>;
  principal: string;
  sourceIp: string;
  config: Record<string, string>;
}

export interface WriteResponse {
  allow: boolean;
  reason?: string;
}

export interface TransformRequest {
  bucket: string;
  key: string;
  contentType: string;
  metadata: Record<string, string>;
  body: Buffer;
  /** x-pinion-param-* query parameters of the GET. */
  params: Record<string, string>;
  config: Record<string, string>;
  principal: string;
}

export interface TransformResponse {
  body?: Uint8Array;
  /** Empty keeps the original content type. */
  contentType?: string;
  /** Non-empty fails the GET. */
  error?: string;
}

export interface Event {
  name: string;
  bucket: string;
  key: string;
  size: number;
  etag: string;
  timeUnixNano: number;
  requestId: string;
  principal: string;
  versionId: string;
  sourceIp: string;
}

export interface EventRequest {
  events: Event[];
  config: Record<string, string>;
}

export interface EventResponse {
  /** Non-empty retries the delivery. */
  error?: string;
}

export interface KMSHandlers {
  generateKey(req: { keyId: string; context: Buffer }): Promise<{ plaintext: Uint8Array; ciphertext: Uint8Array }>;
  decrypt(req: { keyId: string; ciphertext: Buffer; context: Buffer }): Promise<{ plaintext: Uint8Array }>;
}

type MaybePromise<T> = T | Promise<T>;

export declare const plugin: {
  allow(): WriteResponse;
  deny(reason: string): WriteResponse;
  handleWrite(fn: (req: WriteRequest) => MaybePromise<WriteResponse>): void;
  handleTransform(fn: (req: TransformRequest) => MaybePromise<TransformResponse>): void;
  handleEvents(fn: (req: EventRequest) => MaybePromise<EventResponse>): void;
  handleKMS(h: KMSHandlers): void;
  setInfo(name: string, version: string): void;
  log(level: "debug" | "info" | "warn" | "error", msg: string): void;
  main(): Promise<Http2Server>;
};

export declare function serve(token: string, writeLine: (line: string) => void): Promise<Http2Server>;
export declare function createHandler(token: string): (stream: ServerHttp2Stream, headers: IncomingHttpHeaders) => void;

export interface SignOptions {
  accessKey: string;
  secretKey: string;
  sessionToken?: string;
  region?: string;
  service?: string;
  date?: Date;
}

export declare function signV4(
  req: { method: string; url: string | URL; headers?: Record<string, string>; body?: Uint8Array | string },
  opts: SignOptions,
): Record<string, string>;

export declare class AdminError extends Error {
  status: number;
  code: string;
  hint?: string;
}

export declare class AdminClient {
  constructor(opts: { endpoint: string; accessKey: string; secretKey: string; sessionToken?: string; region?: string });
  request(method: string, path: string, body?: unknown): Promise<any>;
  info(): Promise<Record<string, unknown>>;
  search(query: string, opts?: { bucket?: string; limit?: number; after?: string }): Promise<{
    objects: { bucket: string; key: string; size: number; etag: string; modified: string; contentType?: string; tags?: Record<string, string>; meta?: Record<string, string> }[];
    scanned: number;
    truncated: boolean;
    next?: string;
  }>;
  approvals(status?: string): Promise<{ id: string; tool: string; summary: string; requester: string; status: string; result?: string; error?: string }[]>;
  decide(id: string, approve: boolean): Promise<{ id: string; status: string; result?: string; error?: string }>;
  plugins(): Promise<{ name: string; version: string; api: string; runtime: string; state: string; calls: number; failures: number; lastError?: string }[]>;
  reloadPlugin(name?: string): Promise<unknown>;
}

export declare function webhookHook(
  decide: (req: Partial<WriteRequest> & { version: number }) => MaybePromise<WriteResponse>,
  opts?: { token?: string },
): (req: IncomingMessage, res: ServerResponse) => void;

export declare const messages: Record<string, { encode(v: any): Buffer; decode(b: Uint8Array): any }>;
