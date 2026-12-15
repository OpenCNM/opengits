import { LLM_GATEWAY_PING_INTERVAL_MS } from '@/lib/constants';
import { ignoreBestEffort } from '@/lib/best-effort';
import { normalizeStreamPart } from './stream-normalizer';
import type { MetaBriefState } from './registry';
import type { LlmGatewayErrorCode } from './upstream-error';

export type LlmGatewayStreamEvent =
  | { type: 'ping' }
  | { type: 'reset'; reason?: string }
  | { type: 'chunk'; delta: string; kind?: 'content' | 'reasoning' }
  | {
      type: 'done';
      ok: true;
      text?: string;
      object?: unknown;
      mode?: 'json_schema' | 'json_mode';
      finishReason?: unknown;
      usage?: unknown;
      briefState?: MetaBriefState;
      actualProvider?: string;
      actualModel?: string;
      fallbackFrom?: string;
    }
  | {
      type: 'error';
      ok: false;
      code: LlmGatewayErrorCode;
      message: string;
      provider?: string;
      model?: string;
      upstreamStatus?: number;
      upstreamCode?: string;
    };

export type StreamOutcome = 'success' | 'error' | 'cancelled';

export interface StreamSessionOptions {
  purpose: string;
  callId?: string;
  pingIntervalMs?: number;
  signal?: AbortSignal;
}

export interface StreamMetadataInput {
  finishReason?: Promise<unknown> | unknown;
  rawFinishReason?: Promise<unknown> | unknown;
  usage?: Promise<unknown> | unknown;
  getStreamError?: () => unknown;
}

/**
 * Encapsulates NDJSON LLM stream lifecycle, ping keepalive, part/event conservation counters,
 * and causal termination ordering (upstreamAbort -> removeListener -> cleanup -> emitSummary -> close).
 */
export class StreamSession {
  readonly callId: string;
  readonly upstreamAbort = new AbortController();

  private readonly purpose: string;
  private readonly pingIntervalMs: number;
  private readonly parentSignal?: AbortSignal;
  private readonly isTraceEnabled: boolean;
  private readonly encoder = new TextEncoder();
  private readonly startTime = Date.now();

  private readonly partsHistogram = {
    text: 0,
    reasoning: 0,
    other: 0,
    unknown: 0,
  };

  private readonly eventsHistogram = {
    chunk_content: 0,
    chunk_reasoning: 0,
    ping: 0,
  };

  private pingTimer: ReturnType<typeof setInterval> | null = null;
  private release: (() => void) | null = null;
  private streamController: ReadableStreamDefaultController<Uint8Array> | null = null;

  private ttfbMs = -1;
  private firstContentMs = -1;
  private outcome: StreamOutcome = 'success';
  private summaryLogged = false;
  private isCancelled = false;
  private terminated = false;
  private hasLoggedDroppedFrame = false;
  private hasLoggedUnknownPart = false;
  private cascadeResetPending = false;
  private attemptContentChunks = 0;

  private readonly abortHandler: () => void;

  constructor(options: StreamSessionOptions) {
    this.purpose = options.purpose;
    this.pingIntervalMs = options.pingIntervalMs ?? LLM_GATEWAY_PING_INTERVAL_MS;
    this.parentSignal = options.signal;
    this.callId =
      options.callId ||
      (typeof crypto !== 'undefined' && crypto.randomUUID
        ? crypto.randomUUID().slice(0, 8)
        : Math.random().toString(16).slice(2, 10));

    const traceEnv = process.env.LLM_STREAM_TRACE?.trim();
    this.isTraceEnabled = Boolean(
      traceEnv &&
        (traceEnv === '*' ||
          traceEnv === '1' ||
          traceEnv === 'true' ||
          traceEnv
            .split(',')
            .map((s) => s.trim())
            .includes(options.purpose))
    );

    this.abortHandler = () => {
      this.terminate('cancelled', this.parentSignal?.reason ?? 'client signal aborted');
    };

    if (this.parentSignal) {
      if (this.parentSignal.aborted) {
        this.abortHandler();
      } else {
        this.parentSignal.addEventListener('abort', this.abortHandler, { once: true });
      }
    }
  }

  get cancelled(): boolean {
    return this.isCancelled || Boolean(this.parentSignal?.aborted) || this.outcome === 'cancelled';
  }

  get currentOutcome(): StreamOutcome {
    return this.outcome;
  }

  setOutcome(outcome: StreamOutcome): void {
    this.outcome = outcome;
    if (outcome === 'cancelled') {
      this.isCancelled = true;
    }
  }

  setRelease(fn: (() => void) | null): void {
    this.release = fn;
  }

  releaseSlot(): void {
    if (this.release) {
      const fn = this.release;
      this.release = null;
      fn();
    }
  }

  recordTextPart(): void {
    this.partsHistogram.text++;
  }

  recordOtherPart(): void {
    this.partsHistogram.other++;
  }

  /**
   * Binds the ReadableStream controller and starts the keepalive ping timer.
   * Returns false if the session was already terminated/aborted prior to start().
   */
  attachController(controller: ReadableStreamDefaultController<Uint8Array>): boolean {
    this.streamController = controller;
    if (this.terminated || this.cancelled) {
      this.terminate('cancelled', this.parentSignal?.reason ?? 'client signal aborted');
      this.closeController();
      return false;
    }
    if (this.pingIntervalMs > 0) {
      this.pingTimer = setInterval(() => {
        this.send({ type: 'ping' });
      }, this.pingIntervalMs);
    }
    return true;
  }

  send(event: LlmGatewayStreamEvent): void {
    if (this.cancelled) {
      this.terminate('cancelled', this.parentSignal?.reason ?? 'stream cancelled');
      return;
    }
    if (this.ttfbMs === -1) {
      this.ttfbMs = Date.now() - this.startTime;
    }
    if (event.type === 'ping') {
      this.eventsHistogram.ping++;
    } else if (event.type === 'chunk') {
      if (event.kind === 'reasoning') {
        this.eventsHistogram.chunk_reasoning++;
      } else {
        this.eventsHistogram.chunk_content++;
        if (this.firstContentMs === -1) {
          this.firstContentMs = Date.now() - this.startTime;
        }
      }
    }

    if (this.isTraceEnabled) {
      console.debug(
        `[llm-stream-trace] call=${this.callId} purpose=${this.purpose} event=${event.type}${
          event.type === 'chunk'
            ? ` kind=${event.kind ?? 'content'} delta=${JSON.stringify(event.delta)}`
            : ''
        }`
      );
    }

    if (!this.streamController) return;
    try {
      this.streamController.enqueue(this.encoder.encode(JSON.stringify(event) + '\n'));
    } catch {
      ignoreBestEffort();
      this.terminate('cancelled', 'stream enqueue failed');
    }
  }

  beginCascadeAttempt(): void {
    this.attemptContentChunks = 0;
  }

  hasEmittedContentInAttempt(): boolean {
    return this.attemptContentChunks > 0;
  }

  getObservedReasoningParts(): number {
    return this.partsHistogram.reasoning;
  }

  // Defer sending "reset" until the backup candidate actually emits a chunk so a skipped (OPEN) or
  // zero-byte backup failure never wipes the prior candidate's salvageable partial output.
  resetForCascade(): void {
    if (this.eventsHistogram.chunk_content > 0 || this.eventsHistogram.chunk_reasoning > 0) {
      this.cascadeResetPending = true;
    }
  }

  private flushPendingCascadeReset(): void {
    if (!this.cascadeResetPending) return;
    this.cascadeResetPending = false;
    this.send({ type: 'reset', reason: 'cascade' });
    this.eventsHistogram.chunk_content = 0;
    this.eventsHistogram.chunk_reasoning = 0;
    this.partsHistogram.text = 0;
    this.partsHistogram.reasoning = 0;
  }

  // Surface AI SDK error/abort parts immediately instead of letting finishReason collapse to NoOutputGeneratedError.
  async pump(streamResult: {
    fullStream: AsyncIterable<unknown>;
    getStreamError?: () => unknown;
  }): Promise<string> {
    let fullText = '';
    for await (const rawPart of streamResult.fullStream) {
      if (this.cancelled) {
        this.isCancelled = true;
        this.outcome = 'cancelled';
        this.upstreamAbort.abort();
        break;
      }
      if (rawPart && typeof rawPart === 'object' && !Array.isArray(rawPart)) {
        const rec = rawPart as Record<string, unknown>;
        if (rec.type === 'error') {
          const partErr = rec.error ?? streamResult.getStreamError?.();
          if (partErr instanceof Error) {
            throw partErr;
          }
          throw new Error(
            typeof partErr === 'string' && partErr
              ? partErr
              : JSON.stringify(partErr ?? 'Upstream stream error')
          );
        }
        if (rec.type === 'abort') {
          const reason = typeof rec.reason === 'string' && rec.reason ? rec.reason : 'Upstream stream aborted';
          throw new Error(reason);
        }
      }

      const norm = normalizeStreamPart(rawPart);
      if (norm.kind === 'unknown' && !this.hasLoggedUnknownPart) {
        this.hasLoggedUnknownPart = true;
        console.warn(
          `[llm-stream] STREAM_UNKNOWN_PART: unknown part.type='${norm.rawType}' keys=${JSON.stringify(norm.keys ?? [])}`
        );
      }

      if ((norm.kind === 'content' || norm.kind === 'reasoning') && !norm.text && !this.hasLoggedDroppedFrame) {
        this.hasLoggedDroppedFrame = true;
        console.error(
          `[llm-stream] STREAM_SHAPE_DRIFT: ${norm.rawType || norm.kind} missing text payload on frame 1! actual_keys=${JSON.stringify(norm.keys ?? [])}`
        );
      }

      if (norm.kind === 'content' && norm.text) {
        this.flushPendingCascadeReset();
        this.partsHistogram.text++;
        this.attemptContentChunks++;
        fullText += norm.text;
        this.send({ type: 'chunk', kind: 'content', delta: norm.text });
      } else if (norm.kind === 'reasoning' && norm.text) {
        this.flushPendingCascadeReset();
        this.partsHistogram.reasoning++;
        this.send({ type: 'chunk', kind: 'reasoning', delta: norm.text });
      } else if (norm.kind === 'content') {
        this.partsHistogram.text++;
      } else if (norm.kind === 'reasoning') {
        this.partsHistogram.reasoning++;
      } else if (norm.kind === 'other') {
        this.partsHistogram.other++;
      } else {
        this.partsHistogram.unknown++;
      }
    }
    return fullText;
  }

  async resolveMetadata(
    streamResult: StreamMetadataInput
  ): Promise<{ finishReason: unknown; rawFinishReason?: unknown; usage: unknown }> {
    try {
      const finishReason = await Promise.resolve(streamResult.finishReason ?? 'stop');
      const rawFinishReason =
        streamResult.rawFinishReason !== undefined
          ? await Promise.resolve(streamResult.rawFinishReason)
          : undefined;
      const usage = await Promise.resolve(streamResult.usage);
      return { finishReason, rawFinishReason, usage };
    } catch (metaErr) {
      const captured = streamResult.getStreamError?.();
      throw captured ?? metaErr;
    }
  }

  // Terminate causally: abort upstream generation before releasing concurrency slots and logging summary.
  terminate(terminalOutcome: StreamOutcome, abortReason?: unknown): void {
    if (this.terminated) return;
    this.terminated = true;
    this.outcome = terminalOutcome;
    if (terminalOutcome !== 'success') {
      this.isCancelled = terminalOutcome === 'cancelled';
      if (!this.upstreamAbort.signal.aborted) {
        this.upstreamAbort.abort(abortReason ?? terminalOutcome);
      }
    }
    if (this.parentSignal) {
      this.parentSignal.removeEventListener('abort', this.abortHandler);
    }
    this.cleanup();
    this.emitSummary();
    this.closeController();
  }

  private cleanup(): void {
    if (this.pingTimer) {
      clearInterval(this.pingTimer);
      this.pingTimer = null;
    }
    this.releaseSlot();
  }

  private closeController(): void {
    if (!this.streamController) return;
    try {
      this.streamController.close();
    } catch {
      ignoreBestEffort();
    }
    this.streamController = null;
  }

  private emitSummary(): void {
    if (this.summaryLogged) return;
    this.summaryLogged = true;

    const totalMs = Date.now() - this.startTime;
    if (this.ttfbMs === -1) {
      this.ttfbMs = totalMs;
    }

    if (this.partsHistogram.reasoning > 0 && this.eventsHistogram.chunk_reasoning === 0) {
      console.error(
        `[llm-stream] STREAM_SHAPE_MISMATCH: reasoning parts received (${this.partsHistogram.reasoning}) but 0 chunk_reasoning events emitted! call=${this.callId}`
      );
    }

    console.log(
      `[llm-stream] call=${this.callId} purpose=${this.purpose} outcome=${this.outcome} parts={text:${this.partsHistogram.text},reasoning:${this.partsHistogram.reasoning},other:${this.partsHistogram.other},unknown:${this.partsHistogram.unknown}} events={chunk_content:${this.eventsHistogram.chunk_content},chunk_reasoning:${this.eventsHistogram.chunk_reasoning},ping:${this.eventsHistogram.ping}} ttfb_ms=${this.ttfbMs} total_ms=${totalMs}`
    );
  }
}
