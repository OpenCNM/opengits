import { ignoreBestEffort } from '@/lib/best-effort';

export async function withTimeout<T>(
  promise: Promise<T> | (() => Promise<T>),
  ms: number = 3000,
  fallback?: T
): Promise<T> {
  const p = typeof promise === 'function' ? promise() : promise;
  let timer: NodeJS.Timeout | null = null;
  const timeoutPromise = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      reject(new Error(`Operation timed out after ${ms}ms`));
    }, ms);
  });

  try {
    const result = await Promise.race([p, timeoutPromise]);
    return result;
  } catch (err) {
    if (fallback !== undefined) {
      return fallback;
    }
    throw err;
  } finally {
    if (timer) clearTimeout(timer);
  }
}

export async function withAbortTimeout<T>(
  operation: (signal: AbortSignal) => Promise<T>,
  ms: number,
  label: string = 'Operation',
): Promise<T> {
  const controller = new AbortController();
  let timer: NodeJS.Timeout | null = null;
  const timeoutPromise = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      const err = new Error(`${label} timed out after ${ms}ms`);
      controller.abort(err);
      reject(err);
    }, ms);
  });

  const opPromise = Promise.resolve().then(() => operation(controller.signal));
  opPromise.catch(ignoreBestEffort);

  try {
    return await Promise.race([opPromise, timeoutPromise]);
  } finally {
    if (timer) clearTimeout(timer);
  }
}
