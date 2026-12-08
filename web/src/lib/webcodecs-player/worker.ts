/**
 * Web Worker for WebCodecs video decoding.
 *
 * Runs the VideoDecoder off the main thread to avoid blocking UI.
 * Receives codec info and NALUs via postMessage, sends decoded frames back.
 *
 * Message protocol (main → worker):
 *   { type: 'codec-info', data: { codec, profile, level, sps, pps, vps? }, attempt? }
 *   { type: 'video-frame', data: { pts, isKeyframe, nalus } }
 *   { type: 'quality-sample', attempt }
 *   { type: 'reset' }
 *   { type: 'close' }
 *
 * Message protocol (worker → main):
 *   { type: 'frame', data: VideoFrame, attempt? } — transferable frame for rendering
 *   { type: 'error', error: string, attempt? }     — error notification
 *   { type: 'quality-sample', droppedFrames, attempt }
 *
 * NOTE: This file uses a plain module pattern (no ES imports in worker context).
 * The build system (Vite) will bundle this as a web worker entry.
 */

// ─── Inline imports (bundled by Vite) ────────────────────────────────────

import { Decoder } from './decoder';
import type { CodecInfo } from './protocol';

// ─── Decoder state ─────────────────────────────────────────────────────────

let decoder: Decoder | null = null;
let decoderAttempt: number | undefined;
let previousDecoderDrops = 0;

// ─── Message handler ──────────────────────────────────────────────────────

self.onmessage = (event: MessageEvent) => {
  const msg = event.data;

  switch (msg.type) {
    case 'codec-info':
      handleCodecInfo(msg.data, msg.attempt);
      break;

    case 'video-frame':
      handleVideoFrame(msg.data);
      break;
    case 'quality-sample':
      if (decoder && msg.attempt === decoderAttempt) {
        self.postMessage({
          type: 'quality-sample',
          droppedFrames: previousDecoderDrops + decoder.frameDropCount,
          attempt: decoderAttempt,
        });
      }
      break;

    case 'reset':
      handleReset();
      break;

    case 'close':
      handleClose();
      break;
  }
};

// ─── Handlers ────────────────────────────────────────────────────────────

async function handleCodecInfo(data: CodecInfo, attempt?: number): Promise<void> {
  if (attempt !== undefined && attempt === decoderAttempt) {
    previousDecoderDrops += decoder?.frameDropCount ?? 0;
  } else {
    previousDecoderDrops = 0;
  }
  decoder?.close();

  const currentDecoder = new Decoder();
  decoder = currentDecoder;
  decoderAttempt = attempt;

  // Set frame output callback — forward to main thread
  currentDecoder.onFrame((frame: VideoFrame) => {
    try {
      const message = attempt === undefined
        ? { type: 'frame', data: frame }
        : { type: 'frame', data: frame, attempt };
      self.postMessage(message, [frame] as any);
    } catch {
      // postMessage failed — frame still owned by worker, must close to prevent GPU leak
      try { frame.close(); } catch { /* already closed */ }
      throw new Error('Failed to transfer frame to main thread');
    }
  });

  // Set error callback — forward to main thread
  currentDecoder.onError((err: Error) => {
    reportError(err.message, attempt);
  });

  try {
    await currentDecoder.configure(data);
  } catch (error) {
    if (decoder === currentDecoder) {
      reportError(error instanceof Error ? error.message : 'Codec configuration failed', attempt);
    }
  }
}

function reportError(error: string, attempt: number | undefined): void {
  self.postMessage(attempt === undefined ? { type: 'error', error } : { type: 'error', error, attempt });
}

function handleVideoFrame(data: {
  pts: number;
  isKeyframe: boolean;
  nalus: Uint8Array[];
}): void {
  if (!decoder) return;

  try {
    decoder.decode(data.nalus, data.pts, data.isKeyframe);
  } catch (error) {
    reportError(error instanceof Error ? error.message : 'Decode failed', decoderAttempt);
  }
}

function handleReset(): void {
  if (decoder) {
    decoder.reset();
  }
}

function handleClose(): void {
  if (decoder) {
    decoder.close();
    decoder = null;
  }
  decoderAttempt = undefined;
  previousDecoderDrops = 0;
}
