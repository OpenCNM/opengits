import { describe, expect, it } from 'vitest';
import { extractCodeFenceAnchor } from '@/lib/mdx/code-fence-meta';
import { extractChapterSpineSteps } from '@/lib/docs/chapter-spine';

describe('extractCodeFenceAnchor', () => {
  it('parses file, symbol, and parenthesized line range from resolved fence header', () => {
    const info = extractCodeFenceAnchor('// codex-rs/core/src/session/turn.rs#run_turn (L228-L1081)');
    expect(info).toEqual({
      filePath: 'codex-rs/core/src/session/turn.rs',
      symbol: 'run_turn',
      startLine: 228,
      endLine: 1081,
    });
  });

  it('parses colon line range when symbol is absent', () => {
    const info = extractCodeFenceAnchor('// src/scheduler.go:L10-L42');
    expect(info).toEqual({
      filePath: 'src/scheduler.go',
      symbol: null,
      startLine: 10,
      endLine: 42,
    });
  });
});

describe('extractChapterSpineSteps', () => {
  it('extracts ordered mainline anchors while skipping deep-dive and mermaid blocks', () => {
    const mdx = [
      '## 1. Entrypoint',
      '```mermaid',
      'flowchart LR',
      '  A --> B',
      '```',
      '```rust // core/src/session/handlers.rs#submission_loop (L715-L900)',
      'pub async fn submission_loop() {}',
      '```',
      '<details data-layer="deep">',
      '<summary>Internal helper</summary>',
      '```rust // core/src/session/helper.rs#internal_helper (L10-L20)',
      'fn internal_helper() {}',
      '```',
      '</details>',
      '## 2. Turn Execution',
      '```rust // core/src/session/turn.rs#run_turn (L228-L400)',
      'pub async fn run_turn() {}',
      '```',
      '```rust // core/src/session/turn.rs#run_turn (L228-L400)',
      'pub async fn run_turn() {}',
      '```',
    ].join('\n');

    const steps = extractChapterSpineSteps(mdx);
    expect(steps).toHaveLength(2);
    expect(steps[0]).toMatchObject({
      index: 1,
      filePath: 'core/src/session/handlers.rs',
      fileName: 'handlers.rs',
      symbol: 'submission_loop',
      startLine: 715,
      endLine: 900,
      sectionHeading: '1. Entrypoint',
    });
    expect(steps[1]).toMatchObject({
      index: 2,
      filePath: 'core/src/session/turn.rs',
      fileName: 'turn.rs',
      symbol: 'run_turn',
      startLine: 228,
      endLine: 400,
      sectionHeading: '2. Turn Execution',
    });
  });
});
