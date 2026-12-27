import type { Env, StorageLike } from "../src/lib/access.ts"

class MemoryStorage implements StorageLike {
  values = new Map<string, string>()
  /** Every key this page wrote or removed, in order. */
  writes: string[] = []
  getItem(key: string): string | null {
    return this.values.get(key) ?? null
  }
  setItem(key: string, value: string): void {
    this.writes.push(key)
    this.values.set(key, value)
  }
  removeItem(key: string): void {
    this.writes.push(key)
    this.values.delete(key)
  }
  /** What the console, or a test, puts there: not counted as the page's write. */
  seed(key: string, value: string): void {
    this.values.set(key, value)
  }
}

export const UA = "Mozilla/5.0 (test) QuotaGlance/1"
export const ORIGIN = "http://cpa.test:8317"
export const APP = "/v0/resource/plugins/quota-glance/app"

export type TestEnv = Env & { storage: MemoryStorage; clock: { now: number } }

export function makeEnv(overrides: { origin?: string; pathname?: string; userAgent?: string } = {}): TestEnv {
  const origin = overrides.origin ?? ORIGIN
  const clock = { now: 1_800_000_000 }
  return {
    storage: new MemoryStorage(),
    origin,
    host: new URL(origin).host,
    pathname: overrides.pathname ?? APP,
    userAgent: overrides.userAgent ?? UA,
    now: () => clock.now,
    clock,
  }
}
