'use client';

import React, { useId, useMemo, useRef, useState } from 'react';
import {
  ArrowDown,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  ChevronUp,
  Cpu,
  FileCode,
  Layers,
  RotateCcw,
  Scale,
  Sparkles,
} from 'lucide-react';
import { useCodeDrawerStore } from '@/lib/stores/code-drawer-store';
import {
  computeMemorySegments,
  parseMemoryLayoutSpec,
  parseStateStepperSpec,
  parseTradeoffMatrixSpec,
  type ExplorableWidgetLang,
  type MemoryField,
  type MemoryLayoutSpec,
  type StateStepperSpec,
  type TradeoffMatrixSpec,
  type WidgetSourceRef,
} from '@/lib/mdx/explorable-widgets';

interface RepoContextProps {
  owner?: string;
  repo?: string;
  gitSha?: string;
}

function SourceJumpButton({
  sourceRef,
  owner,
  repo,
  gitSha,
}: { sourceRef?: WidgetSourceRef } & RepoContextProps) {
  if (!sourceRef?.file) return null;
  const cleanFile = sourceRef.file.replace(/^\.?\//, '').trim();
  const shortName = cleanFile.split('/').pop() || cleanFile;
  const lineSuffix = sourceRef.startLine
    ? `:L${sourceRef.startLine}${sourceRef.endLine && sourceRef.endLine !== sourceRef.startLine ? `-L${sourceRef.endLine}` : ''}`
    : sourceRef.symbol
      ? `#${sourceRef.symbol}`
      : '';
  const canOpen = Boolean(owner && repo);

  const handleOpen = () => {
    if (!canOpen || !owner || !repo) return;
    useCodeDrawerStore.getState().openDrawer({
      owner,
      repo,
      sha: gitSha || undefined,
      filePath: cleanFile,
      startLine: sourceRef.startLine,
      endLine: sourceRef.endLine ?? sourceRef.startLine,
      symbol: sourceRef.symbol,
    });
  };

  if (!canOpen) {
    return (
      <span className="inline-flex items-center gap-1 rounded-md border border-theme-border/70 bg-theme-bg/70 px-2 py-0.5 font-mono text-caption text-theme-muted">
        <FileCode className="h-3 w-3 shrink-0" />
        <span className="truncate max-w-[200px]">{shortName}{lineSuffix}</span>
      </span>
    );
  }

  return (
    <button
      type="button"
      onClick={handleOpen}
      className="inline-flex items-center gap-1 rounded-md border border-theme-border/80 bg-theme-bg/80 px-2 py-0.5 font-mono text-caption text-theme-primary transition-colors hover:border-theme-primary/50 hover:bg-theme-primary/10 cursor-pointer"
      title={`${cleanFile}${lineSuffix}`}
    >
      <FileCode className="h-3 w-3 shrink-0" />
      <span className="truncate max-w-[220px]">{shortName}{lineSuffix}</span>
    </button>
  );
}

const FIELD_KIND_STYLES: Record<
  NonNullable<MemoryField['kind']>,
  { chip: string; bar: string; label: string }
> = {
  meta: {
    chip: 'border-sky-500/35 bg-sky-500/10 text-sky-700 dark:text-sky-300',
    bar: 'border-sky-500/40 bg-sky-500/12 hover:bg-sky-500/20',
    label: '元数据',
  },
  tag: {
    chip: 'border-violet-500/35 bg-violet-500/10 text-violet-700 dark:text-violet-300',
    bar: 'border-violet-500/40 bg-violet-500/12 hover:bg-violet-500/20',
    label: '位标/类型',
  },
  payload: {
    chip: 'border-emerald-500/35 bg-emerald-500/10 text-emerald-700 dark:text-emerald-300',
    bar: 'border-emerald-500/40 bg-emerald-500/12 hover:bg-emerald-500/20',
    label: '数据载荷',
  },
  padding: {
    chip: 'border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-300',
    bar: 'border-amber-500/40 bg-amber-500/10 hover:bg-amber-500/18 border-dashed',
    label: '对齐填充',
  },
  pointer: {
    chip: 'border-rose-500/35 bg-rose-500/10 text-rose-700 dark:text-rose-300',
    bar: 'border-rose-500/40 bg-rose-500/12 hover:bg-rose-500/20',
    label: '指针引用',
  },
};

export function MemoryLayoutWidget({
  spec,
  owner,
  repo,
  gitSha,
}: { spec: MemoryLayoutSpec } & RepoContextProps) {
  const baseId = useId();
  const [variantIdx, setVariantIdx] = useState(0);
  const [selectedFieldIdx, setSelectedFieldIdx] = useState(0);
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const safeVariantIdx = Math.min(variantIdx, spec.variants.length - 1);
  const activeVariant = spec.variants[safeVariantIdx];
  const { totalSize, segments } = useMemo(
    () => computeMemorySegments(activeVariant.fields),
    [activeVariant.fields]
  );
  const safeFieldIdx = Math.min(selectedFieldIdx, Math.max(0, segments.length - 1));
  const selectedSeg = segments[safeFieldIdx];

  const handleVariantSwitch = (nextIdx: number, moveFocus = false) => {
    setVariantIdx(nextIdx);
    setSelectedFieldIdx(0);
    if (moveFocus) {
      const btn = tabRefs.current[nextIdx];
      btn?.focus();
      btn?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
  };

  const handleTabKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>, idx: number) => {
    const len = spec.variants.length;
    if (len <= 1) return;
    if (e.key === 'ArrowRight') {
      e.preventDefault();
      handleVariantSwitch((idx + 1) % len, true);
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault();
      handleVariantSwitch((idx - 1 + len) % len, true);
    } else if (e.key === 'Home') {
      e.preventDefault();
      handleVariantSwitch(0, true);
    } else if (e.key === 'End') {
      e.preventDefault();
      handleVariantSwitch(len - 1, true);
    }
  };

  const baselineSize =
    spec.variants.length > 1
      ? Math.max(...spec.variants.map((v) => v.fields.reduce((s, f) => s + f.size, 0)))
      : 0;
  const savedBytes = baselineSize > totalSize ? baselineSize - totalSize : 0;

  return (
    <section
      aria-labelledby={`${baseId}-title`}
      className="my-7 overflow-hidden rounded-2xl border border-theme-border/80 bg-theme-surface/70 shadow-xs"
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-theme-border/70 bg-theme-bg/60 px-4 py-3">
        <div className="min-w-0 flex items-center gap-2.5">
          <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-theme-primary/25 bg-theme-primary/10 text-theme-primary">
            <Cpu className="h-4 w-4" />
          </span>
          <div className="min-w-0">
            <h4 id={`${baseId}-title`} className="truncate text-sm font-semibold text-theme-foreground m-0">
              {spec.title}
            </h4>
            {spec.subtitle && (
              <p className="truncate text-xs text-theme-muted m-0 mt-0.5">{spec.subtitle}</p>
            )}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <span className="rounded-md border border-theme-border/80 bg-theme-bg px-2 py-0.5 font-mono text-caption font-medium text-theme-foreground">
            总计 {totalSize} {spec.unit}
          </span>
          {savedBytes > 0 && (
            <span className="rounded-md border border-emerald-500/35 bg-emerald-500/10 px-2 py-0.5 font-mono text-caption font-medium text-emerald-700 dark:text-emerald-300">
              节省 {savedBytes} {spec.unit}
            </span>
          )}
          <SourceJumpButton sourceRef={spec.sourceRef} owner={owner} repo={repo} gitSha={gitSha} />
        </div>
      </div>

      {spec.variants.length > 1 && (
        <div
          role="tablist"
          aria-label={spec.title}
          className="flex flex-nowrap items-center gap-1 overflow-x-auto border-b border-theme-border/60 bg-theme-bg/40 px-3 pt-2"
        >
          {spec.variants.map((v, idx) => {
            const active = idx === safeVariantIdx;
            const vTotal = v.fields.reduce((s, f) => s + f.size, 0);
            return (
              <button
                key={`${v.label}-${idx}`}
                ref={(el) => {
                  tabRefs.current[idx] = el;
                }}
                id={`${baseId}-vtab-${idx}`}
                type="button"
                role="tab"
                aria-selected={active}
                tabIndex={active ? 0 : -1}
                onClick={() => handleVariantSwitch(idx)}
                onKeyDown={(e) => handleTabKeyDown(e, idx)}
                className={`relative shrink-0 px-3 py-2 text-xs font-medium transition-colors cursor-pointer whitespace-nowrap ${
                  active
                    ? 'text-theme-foreground after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-theme-primary'
                    : 'text-theme-muted hover:text-theme-foreground'
                }`}
              >
                <span>{v.label}</span>
                <span className="ml-1.5 font-mono text-caption opacity-75">
                  ({vTotal}{spec.unit})
                </span>
              </button>
            );
          })}
        </div>
      )}

      <div
        role={spec.variants.length > 1 ? 'tabpanel' : undefined}
        aria-labelledby={spec.variants.length > 1 ? `${baseId}-vtab-${safeVariantIdx}` : undefined}
        className="p-4 space-y-4"
      >
        {activeVariant.summary && (
          <p className="text-xs leading-relaxed text-theme-muted m-0">{activeVariant.summary}</p>
        )}

        <div className="overflow-x-auto pb-1">
          <div className="flex min-w-[420px] items-stretch gap-1.5">
            {segments.map((seg, idx) => {
              const kind = seg.field.kind ?? 'meta';
              const style = FIELD_KIND_STYLES[kind];
              const isSelected = idx === safeFieldIdx;
              return (
                <button
                  key={`${seg.field.name}-${idx}`}
                  type="button"
                  aria-pressed={isSelected}
                  onClick={() => setSelectedFieldIdx(idx)}
                  style={{ flexGrow: Math.max(1, seg.field.size), flexBasis: `${seg.widthPercent}%` }}
                  className={`group relative flex min-w-[76px] flex-col justify-between rounded-xl border p-2.5 text-left transition-all cursor-pointer ${style.bar} ${
                    isSelected
                      ? 'ring-2 ring-theme-primary/70 ring-offset-1 ring-offset-theme-bg border-theme-primary'
                      : ''
                  }`}
                >
                  {seg.field.pointer && (
                    <div className="mb-1 inline-flex items-center gap-0.5 rounded bg-theme-primary px-1.5 py-0.5 font-mono text-caption font-semibold text-theme-bg w-fit">
                      <ArrowDown className="h-2.5 w-2.5" />
                      <span>{seg.field.pointer}</span>
                    </div>
                  )}
                  <div className="flex items-baseline justify-between gap-1">
                    <span className="truncate font-mono text-xs font-semibold text-theme-foreground">
                      {seg.field.name}
                    </span>
                    <span className="shrink-0 font-mono text-caption text-theme-muted">
                      {seg.field.size}{spec.unit}
                    </span>
                  </div>
                  <div className="mt-1.5 flex items-center justify-between font-mono text-caption text-theme-muted">
                    <span>+{seg.offsetStart}</span>
                    <span>+{seg.offsetEnd}</span>
                  </div>
                </button>
              );
            })}
          </div>
        </div>

        {selectedSeg && (
          <div className="rounded-xl border border-theme-border/70 bg-theme-bg/80 p-3.5 text-xs">
            <div className="flex flex-wrap items-center gap-2 mb-1.5">
              <span className="font-mono font-semibold text-theme-foreground text-sm">
                {selectedSeg.field.name}
              </span>
              {selectedSeg.field.type && (
                <code className="rounded bg-theme-surface px-1.5 py-0.5 font-mono text-caption text-theme-muted">
                  {selectedSeg.field.type}
                </code>
              )}
              <span
                className={`rounded-md border px-1.5 py-0.5 text-caption font-medium ${
                  FIELD_KIND_STYLES[selectedSeg.field.kind ?? 'meta'].chip
                }`}
              >
                {FIELD_KIND_STYLES[selectedSeg.field.kind ?? 'meta'].label}
              </span>
              <span className="font-mono text-caption text-theme-muted ml-auto">
                偏移 [{selectedSeg.offsetStart}..{selectedSeg.offsetEnd}) {spec.unit} · 占用 {selectedSeg.field.size} {spec.unit}
              </span>
            </div>
            <p className="m-0 leading-relaxed text-theme-foreground/90">{selectedSeg.field.note}</p>
          </div>
        )}
      </div>
    </section>
  );
}

const STATE_STATUS_STYLES: Record<string, string> = {
  idle: 'border-theme-border/70 bg-theme-bg/70 text-theme-foreground',
  active: 'border-theme-primary/50 bg-theme-primary/10 text-theme-foreground',
  mutated: 'border-amber-500/50 bg-amber-500/12 text-theme-foreground',
  done: 'border-emerald-500/45 bg-emerald-500/10 text-theme-foreground',
  warn: 'border-rose-500/45 bg-rose-500/10 text-theme-foreground',
};

export function StateStepperWidget({
  spec,
  owner,
  repo,
  gitSha,
}: { spec: StateStepperSpec } & RepoContextProps) {
  const baseId = useId();
  const [stepIdx, setStepIdx] = useState(0);
  const tabRefs = useRef<Array<HTMLButtonElement | null>>([]);

  const safeIdx = Math.min(stepIdx, spec.frames.length - 1);
  const current = spec.frames[safeIdx];
  const prev = safeIdx > 0 ? spec.frames[safeIdx - 1] : null;
  const prevMap = useMemo(() => {
    const m = new Map<string, string>();
    if (prev) {
      for (const s of prev.states) {
        m.set(s.name, s.value);
      }
    }
    return m;
  }, [prev]);

  const goTo = (nextIdx: number, moveFocus = false) => {
    const clamped = Math.max(0, Math.min(spec.frames.length - 1, nextIdx));
    setStepIdx(clamped);
    if (moveFocus) {
      const btn = tabRefs.current[clamped];
      btn?.focus();
      btn?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLButtonElement>, idx: number) => {
    const len = spec.frames.length;
    if (e.key === 'ArrowRight') {
      e.preventDefault();
      goTo((idx + 1) % len, true);
    } else if (e.key === 'ArrowLeft') {
      e.preventDefault();
      goTo((idx - 1 + len) % len, true);
    } else if (e.key === 'Home') {
      e.preventDefault();
      goTo(0, true);
    } else if (e.key === 'End') {
      e.preventDefault();
      goTo(len - 1, true);
    }
  };

  return (
    <section
      aria-labelledby={`${baseId}-title`}
      className="my-7 overflow-hidden rounded-2xl border border-theme-border/80 bg-theme-surface/70 shadow-xs"
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-theme-border/70 bg-theme-bg/60 px-4 py-3">
        <div className="min-w-0 flex items-center gap-2.5">
          <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-theme-primary/25 bg-theme-primary/10 text-theme-primary">
            <Layers className="h-4 w-4" />
          </span>
          <div className="min-w-0">
            <h4 id={`${baseId}-title`} className="truncate text-sm font-semibold text-theme-foreground m-0">
              {spec.title}
            </h4>
            {spec.subtitle && (
              <p className="truncate text-xs text-theme-muted m-0 mt-0.5">{spec.subtitle}</p>
            )}
          </div>
        </div>

        <div className="flex items-center gap-1.5">
          <span className="mr-1 font-mono text-caption text-theme-muted">
            {safeIdx + 1} / {spec.frames.length}
          </span>
          <button
            type="button"
            disabled={safeIdx === 0}
            onClick={() => goTo(safeIdx - 1)}
            aria-label="上一步"
            className="inline-flex h-7 w-7 items-center justify-center rounded-lg border border-theme-border/80 bg-theme-bg text-theme-foreground transition-colors hover:border-theme-primary/50 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed"
          >
            <ChevronLeft className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            disabled={safeIdx === spec.frames.length - 1}
            onClick={() => goTo(safeIdx + 1)}
            aria-label="下一步"
            className="inline-flex h-7 w-7 items-center justify-center rounded-lg border border-theme-border/80 bg-theme-bg text-theme-foreground transition-colors hover:border-theme-primary/50 disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed"
          >
            <ChevronRight className="h-3.5 w-3.5" />
          </button>
          <button
            type="button"
            disabled={safeIdx === 0}
            onClick={() => goTo(0)}
            aria-label="重置"
            className="inline-flex h-7 w-7 items-center justify-center rounded-lg border border-theme-border/80 bg-theme-bg text-theme-muted transition-colors hover:text-theme-foreground disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed"
          >
            <RotateCcw className="h-3.5 w-3.5" />
          </button>
        </div>
      </div>

      <div
        role="tablist"
        aria-label={`${spec.title} 步骤`}
        className="flex flex-nowrap items-center gap-1 overflow-x-auto border-b border-theme-border/60 bg-theme-bg/40 px-3 pt-2"
      >
        {spec.frames.map((frame, idx) => {
          const active = idx === safeIdx;
          return (
            <button
              key={`${frame.label}-${idx}`}
              ref={(el) => {
                tabRefs.current[idx] = el;
              }}
              id={`${baseId}-step-${idx}`}
              type="button"
              role="tab"
              aria-selected={active}
              tabIndex={active ? 0 : -1}
              onClick={() => goTo(idx)}
              onKeyDown={(e) => handleKeyDown(e, idx)}
              className={`relative shrink-0 px-3 py-2 text-xs font-medium transition-colors cursor-pointer whitespace-nowrap ${
                active
                  ? 'text-theme-foreground after:absolute after:inset-x-0 after:bottom-0 after:border-b-2 after:border-theme-primary'
                  : 'text-theme-muted hover:text-theme-foreground'
              }`}
            >
              <span className="mr-1.5 font-mono text-caption opacity-70">{idx + 1}.</span>
              <span>{frame.label}</span>
            </button>
          );
        })}
      </div>

      <div
        role="tabpanel"
        aria-labelledby={`${baseId}-step-${safeIdx}`}
        tabIndex={0}
        className="p-4 space-y-3.5"
      >
        <div className="flex flex-wrap items-start justify-between gap-2">
          <p className="text-xs leading-relaxed text-theme-foreground/90 m-0 flex-1 min-w-[200px]">
            {current.summary}
          </p>
          <SourceJumpButton sourceRef={current.sourceRef} owner={owner} repo={repo} gitSha={gitSha} />
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-2.5">
          {current.states.map((st, idx) => {
            const prevVal = prevMap.get(st.name);
            const changedFromPrev = prev !== null && prevVal !== undefined && prevVal !== st.value;
            const effectiveStatus = st.status ?? (changedFromPrev ? 'mutated' : 'idle');
            const cardStyle = STATE_STATUS_STYLES[effectiveStatus] ?? STATE_STATUS_STYLES.idle;
            return (
              <div
                key={`${st.name}-${idx}`}
                className={`rounded-xl border p-3 transition-colors ${cardStyle}`}
              >
                <div className="flex items-center justify-between gap-2">
                  <span className="font-mono text-caption font-semibold text-theme-muted truncate">
                    {st.name}
                  </span>
                  {changedFromPrev && (
                    <span className="rounded bg-amber-500/20 px-1.5 py-0.5 font-mono text-caption font-medium text-amber-700 dark:text-amber-300">
                      已变化
                    </span>
                  )}
                </div>
                <div className="mt-1.5 font-mono text-xs font-medium text-theme-foreground break-words">
                  {st.value}
                </div>
                {changedFromPrev && prevVal && (
                  <div className="mt-1 font-mono text-caption text-theme-muted line-through truncate">
                    {prevVal}
                  </div>
                )}
              </div>
            );
          })}
        </div>

        {current.highlight && (
          <div className="flex items-start gap-2 rounded-xl border border-theme-primary/25 bg-theme-primary/5 px-3 py-2 text-xs text-theme-foreground/90">
            <Sparkles className="mt-0.5 h-3.5 w-3.5 shrink-0 text-theme-primary" />
            <span>{current.highlight}</span>
          </div>
        )}
      </div>
    </section>
  );
}

export function TradeoffMatrixWidget({
  spec,
  owner,
  repo,
  gitSha,
}: { spec: TradeoffMatrixSpec } & RepoContextProps) {
  const baseId = useId();
  const [expandedRows, setExpandedRows] = useState<Record<number, boolean>>({});
  const hasBoundaries = spec.rows.some((r) => Boolean(r.avoidWhen));
  const allExpanded =
    hasBoundaries && spec.rows.every((r, idx) => !r.avoidWhen || Boolean(expandedRows[idx]));

  const toggleRow = (idx: number) => {
    setExpandedRows((prev) => ({ ...prev, [idx]: !prev[idx] }));
  };

  const toggleAll = () => {
    if (allExpanded) {
      setExpandedRows({});
    } else {
      const next: Record<number, boolean> = {};
      spec.rows.forEach((r, idx) => {
        if (r.avoidWhen) next[idx] = true;
      });
      setExpandedRows(next);
    }
  };

  return (
    <section
      aria-labelledby={`${baseId}-title`}
      className="my-7 overflow-hidden rounded-2xl border border-theme-border/80 bg-theme-surface/70 shadow-xs"
    >
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-theme-border/70 bg-theme-bg/60 px-4 py-3">
        <div className="min-w-0 flex items-center gap-2.5">
          <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-theme-primary/25 bg-theme-primary/10 text-theme-primary">
            <Scale className="h-4 w-4" />
          </span>
          <div className="min-w-0">
            <h4 id={`${baseId}-title`} className="truncate text-sm font-semibold text-theme-foreground m-0">
              {spec.title}
            </h4>
            {spec.subtitle && (
              <p className="truncate text-xs text-theme-muted m-0 mt-0.5">{spec.subtitle}</p>
            )}
          </div>
        </div>

        {hasBoundaries && (
          <button
            type="button"
            onClick={toggleAll}
            className="inline-flex items-center gap-1 rounded-lg border border-theme-border/80 bg-theme-bg px-2.5 py-1 text-xs font-medium text-theme-muted transition-colors hover:border-theme-primary/40 hover:text-theme-foreground cursor-pointer"
          >
            {allExpanded ? <ChevronUp className="h-3.5 w-3.5" /> : <ChevronDown className="h-3.5 w-3.5" />}
            <span>{allExpanded ? '收起适用边界' : '展开全部边界'}</span>
          </button>
        )}
      </div>

      <div
        role="region"
        aria-labelledby={`${baseId}-title`}
        tabIndex={0}
        className="overflow-x-auto"
      >
        <table className="w-full min-w-[560px] border-separate border-spacing-0 text-left text-xs">
          <thead>
            <tr className="bg-theme-bg/70 text-theme-muted">
              <th
                scope="col"
                className="sticky top-0 z-10 border-b border-theme-border/70 bg-theme-bg/95 px-4 py-2.5 font-semibold w-[26%]"
              >
                设计决策
              </th>
              <th
                scope="col"
                className="sticky top-0 z-10 border-b border-theme-border/70 bg-theme-bg/95 px-4 py-2.5 font-semibold w-[37%]"
              >
                物理收益
              </th>
              <th
                scope="col"
                className="sticky top-0 z-10 border-b border-theme-border/70 bg-theme-bg/95 px-4 py-2.5 font-semibold w-[37%]"
              >
                工程代价与边界
              </th>
            </tr>
          </thead>
          <tbody>
            {spec.rows.map((row, idx) => {
              const isOpen = Boolean(expandedRows[idx]);
              return (
                <tr
                  key={`${row.decision}-${idx}`}
                  className="align-top transition-colors hover:bg-theme-bg/40"
                >
                  <th
                    scope="row"
                    className="border-b border-theme-border/50 px-4 py-3 font-medium text-theme-foreground"
                  >
                    <div className="leading-relaxed">{row.decision}</div>
                    {row.sourceRef && (
                      <div className="mt-2">
                        <SourceJumpButton
                          sourceRef={row.sourceRef}
                          owner={owner}
                          repo={repo}
                          gitSha={gitSha}
                        />
                      </div>
                    )}
                  </th>
                  <td className="border-b border-theme-border/50 px-4 py-3 leading-relaxed text-emerald-700 dark:text-emerald-300">
                    {row.gain}
                  </td>
                  <td className="border-b border-theme-border/50 px-4 py-3 leading-relaxed text-theme-foreground/90">
                    <div>{row.cost}</div>
                    {row.avoidWhen && (
                      <div className="mt-2">
                        <button
                          type="button"
                          aria-expanded={isOpen}
                          onClick={() => toggleRow(idx)}
                          className="inline-flex items-center gap-1 text-caption font-medium text-amber-700 dark:text-amber-300 hover:underline cursor-pointer"
                        >
                          {isOpen ? <ChevronUp className="h-3 w-3" /> : <ChevronDown className="h-3 w-3" />}
                          <span>何时不要照搬</span>
                        </button>
                        {isOpen && (
                          <div className="mt-1.5 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-2 text-caption leading-relaxed text-theme-foreground/90">
                            {row.avoidWhen}
                          </div>
                        )}
                      </div>
                    )}
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </section>
  );
}

export function ExplorableWidgetBlock({
  lang,
  code,
  owner,
  repo,
  gitSha,
}: {
  lang: ExplorableWidgetLang;
  code: string;
} & RepoContextProps) {
  if (lang === 'memory-layout') {
    const parsed = parseMemoryLayoutSpec(code);
    if (!parsed.ok) return null;
    return <MemoryLayoutWidget spec={parsed.data} owner={owner} repo={repo} gitSha={gitSha} />;
  }
  if (lang === 'state-stepper') {
    const parsed = parseStateStepperSpec(code);
    if (!parsed.ok) return null;
    return <StateStepperWidget spec={parsed.data} owner={owner} repo={repo} gitSha={gitSha} />;
  }
  const parsed = parseTradeoffMatrixSpec(code);
  if (!parsed.ok) return null;
  return <TradeoffMatrixWidget spec={parsed.data} owner={owner} repo={repo} gitSha={gitSha} />;
}

export default ExplorableWidgetBlock;
