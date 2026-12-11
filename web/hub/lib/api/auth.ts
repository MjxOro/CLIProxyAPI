// The management key lives in localStorage ("remember on this device") or sessionStorage, as in the old hub page.
const STORE = "cpa-hub-key";

let current = "";

export function loadKey(): string {
  current = localStorage.getItem(STORE) || sessionStorage.getItem(STORE) || "";
  return current;
}

export function getKey(): string {
  return current;
}

export function saveKey(key: string, remember: boolean): void {
  clearKey();
  current = key;
  (remember ? localStorage : sessionStorage).setItem(STORE, key);
}

export function clearKey(): void {
  current = "";
  localStorage.removeItem(STORE);
  sessionStorage.removeItem(STORE);
}
