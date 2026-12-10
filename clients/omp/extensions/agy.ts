// agy: hands tasks to Google's Antigravity CLI (agy) as a terminal agent, preferring the hub's
// /v1/agy session bridge (one Google login on the hub, accessible from every device) and falling
// back to a local agy binary when the hub is unavailable.
//
// agy always runs unmodified with its own tools and native --conversation persistence so prompt
// caching stays warm across multi-turn back-and-forth sessions (Google Antigravity terms §6).
import type { ExtensionAPI } from "@oh-my-pi/pi-coding-agent";
import { existsSync, readFileSync, statSync } from "node:fs";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { homedir, hostname, tmpdir } from "node:os";
import { join } from "node:path";

const AGY = process.env.AGY_BIN ?? join(homedir(), ".local/bin/agy");
const DEFAULT_BASE_URL = "https://cliproxy.risktozero.sh";
const KEY_FILE = join(homedir(), ".config/cliproxy/api-key");
const DEFAULT_MODEL = "gemini-4-hydrogen";
const EFFORTS = ["low", "medium", "high", "xhigh", "max"] as const;
const MAX_FILE_BYTES = 10 * 1024 * 1024;
const MAX_UPLOAD_BYTES = 100 * 1024 * 1024;
const HUB_INFO_TTL_MS = 60_000;

interface HubModelSpec {
	id: string;
	name?: string;
	efforts?: string[];
}

interface HubUsage {
	input_tokens?: number;
	output_tokens?: number;
	thinking_tokens?: number;
	cache_read_tokens?: number;
	total_tokens?: number;
}

interface HubSessionSummary {
	id: string;
	title?: string;
	status: string;
	model: string;
	effort: string;
	mode?: string;
	workspace_kind: string;
	cwd: string;
	conversation_id?: string;
	turns_count: number;
	usage?: HubUsage;
	cache_hit_percent?: number;
	cost_usd?: number;
	created_at?: string;
	updated_at?: string;
}

interface HubTurnRecord {
	index: number;
	prompt: string;
	response: string;
	status: string;
	error?: string;
	denied_actions?: unknown;
	model: string;
	effort: string;
	conversation_id?: string;
	duration_seconds?: number;
	num_turns?: number;
	usage?: HubUsage;
	cache_hit_percent?: number;
	cost_usd?: number;
	changed_files?: string[];
}

interface HubInfo {
	available: boolean;
	signed_in: boolean;
	detail?: string;
	host?: string;
	default_model?: string;
	default_effort?: string;
	models?: HubModelSpec[];
	quota?: {
		plan_tier?: string;
		email?: string;
		error?: string;
		buckets?: Record<string, { remaining_fraction?: number; remaining_amount?: number; reset_in_seconds?: number; disabled?: boolean }>;
	};
	sessions?: HubSessionSummary[];
}

let localEfforts: Promise<Map<string, string[]>> | undefined;
let hubInfoCache: { info: HubInfo; at: number } | undefined;

function hubBaseUrl(): string {
	return (process.env.CLIPROXY_BASE_URL || DEFAULT_BASE_URL).replace(/\/+$/, "");
}

function hubApiKey(): string | undefined {
	const envKey = process.env.CLIPROXY_API_KEY?.trim();
	if (envKey) return envKey;
	if (!existsSync(KEY_FILE)) return undefined;
	try {
		const raw = readFileSync(KEY_FILE, "utf8").trim();
		return raw || undefined;
	} catch {
		return undefined;
	}
}

function isSameHost(hubHost: string | undefined): boolean {
	const a = (hubHost ?? "").trim().split(".")[0]?.toLowerCase() ?? "";
	const b = hostname().trim().split(".")[0]?.toLowerCase() ?? "";
	return a.length > 0 && a === b;
}

function loadLocalEfforts(): Promise<Map<string, string[]>> {
	localEfforts ??= (async () => {
		const proc = Bun.spawn([AGY, "models"], { stdout: "pipe", stderr: "ignore" });
		const out = await new Response(proc.stdout).text();
		const byModel = new Map<string, string[]>();
		for (const line of out.split("\n")) {
			const id = line.split("\t")[0]?.trim() ?? "";
			const match = /^(.+)-(low|medium|high|xhigh|max)$/.exec(id);
			if (!match) continue;
			const list = byModel.get(match[1]) ?? [];
			list.push(match[2]);
			byModel.set(match[1], list);
		}
		if (byModel.size === 0) localEfforts = undefined;
		return byModel;
	})();
	return localEfforts;
}

function fromThinking(level: string | undefined): string {
	switch (level) {
		case "minimal":
		case "low":
			return "low";
		case "medium":
			return "medium";
		case "xhigh":
		case "max":
			return "xhigh";
		default:
			return "high";
	}
}

function clamp(wanted: string, offered: string[] | undefined): string {
	if (!offered?.length) return wanted;
	const rank = (e: string) => EFFORTS.indexOf(e as (typeof EFFORTS)[number]);
	const sorted = [...offered].sort((a, b) => rank(a) - rank(b));
	return sorted.filter(e => rank(e) <= rank(wanted)).pop() ?? sorted[0];
}

async function hubFetch(path: string, key: string, init: RequestInit = {}): Promise<Response> {
	const headers = new Headers(init.headers);
	headers.set("Authorization", `Bearer ${key}`);
	const res = await fetch(`${hubBaseUrl()}${path}`, { ...init, headers });
	if (!res.ok) {
		const text = await res.text().catch(() => "");
		let msg = text.slice(0, 400);
		try {
			const parsed = JSON.parse(text) as { error?: string | { message?: string }; message?: string };
			if (typeof parsed.error === "string") msg = parsed.error;
			else if (parsed.error?.message) msg = parsed.error.message;
			else if (parsed.message) msg = parsed.message;
		} catch {}
		throw new Error(`hub ${init.method ?? "GET"} ${path}: HTTP ${res.status}${msg ? `: ${msg}` : ""}`);
	}
	return res;
}

async function discoverHub(key: string | undefined, refresh = false): Promise<HubInfo | null> {
	if (!key || process.env.AGY_MODE === "local") return null;
	if (!refresh && hubInfoCache && Date.now() - hubInfoCache.at < HUB_INFO_TTL_MS) {
		return hubInfoCache.info;
	}
	try {
		const res = await hubFetch(refresh ? "/v1/agy?refresh=1" : "/v1/agy", key, {
			signal: AbortSignal.timeout(3000),
		});
		const info = (await res.json()) as HubInfo;
		if (info.available && info.signed_in) {
			hubInfoCache = { info, at: Date.now() };
		}
		return info;
	} catch {
		return null;
	}
}

async function gitToplevel(cwd: string): Promise<string | null> {
	const proc = Bun.spawn(["git", "-C", cwd, "rev-parse", "--show-toplevel"], {
		stdout: "pipe",
		stderr: "ignore",
	});
	const out = (await new Response(proc.stdout).text()).trim();
	return (await proc.exited) === 0 && out ? out : null;
}

async function uploadWorkspace(sessionId: string, dir: string, key: string, signal?: AbortSignal): Promise<{ files_count: number; commit: string }> {
	const gitRoot = await gitToplevel(dir);
	const root = gitRoot ?? dir;
	const isGit = gitRoot !== null;
	const work = await mkdtemp(join(tmpdir(), "omp-hub-agy-"));
	try {
		const listProc = isGit
			? Bun.spawn(["git", "-C", root, "ls-files", "-co", "--exclude-standard", "-z"], { stdout: "pipe", stderr: "pipe", signal })
			: Bun.spawn(["find", ".", "-path", "./.git", "-prune", "-o", "(", "-type", "f", "-o", "-type", "l", ")", "-print0"], {
					cwd: root,
					stdout: "pipe",
					stderr: "pipe",
					signal,
			  });
		const rawList = await new Response(listProc.stdout).text();
		if ((await listProc.exited) !== 0) {
			throw new Error("failed to enumerate workspace files for sync");
		}
		const kept: string[] = [];
		for (const entry of rawList.split("\0")) {
			const rel = entry.replace(/^\.\//, "");
			if (!rel || `/${rel}/`.includes("/.git/")) continue;
			try {
				const st = statSync(join(root, rel));
				if (st.isFile() && st.size > MAX_FILE_BYTES) continue;
				if (st.isFile() || st.isSymbolicLink()) kept.push(rel);
			} catch {}
		}
		if (kept.length === 0) throw new Error(`nothing to sync in ${root}`);
		const listPath = join(work, "files.list");
		const archivePath = join(work, "workspace.tar.gz");
		await writeFile(listPath, `${kept.join("\0")}\0`);
		const tarProc = Bun.spawn(["tar", "-czf", archivePath, "-C", root, "--null", "-T", listPath], {
			env: { ...process.env, COPYFILE_DISABLE: "1" },
			stdout: "ignore",
			stderr: "pipe",
			signal,
		});
		const tarErr = await new Response(tarProc.stderr).text();
		if ((await tarProc.exited) !== 0) {
			throw new Error(`tar workspace failed: ${tarErr.trim()}`);
		}
		const archive = Bun.file(archivePath);
		if (archive.size > MAX_UPLOAD_BYTES) {
			throw new Error("workspace archive exceeds 100 MB limit");
		}
		const res = await hubFetch(`/v1/agy/sessions/${sessionId}/workspace`, key, {
			method: "PUT",
			headers: { "Content-Type": "application/gzip" },
			body: archive,
			signal,
		});
		return (await res.json()) as { files_count: number; commit: string };
	} finally {
		await rm(work, { recursive: true, force: true }).catch(() => {});
	}
}

async function streamHubTurn(
	path: string,
	body: Record<string, unknown>,
	key: string,
	signal: AbortSignal | undefined,
	onUpdate?: (update: { content: { type: "text"; text: string }[]; details?: Record<string, unknown> }) => void,
): Promise<{ session: HubSessionSummary; turn: HubTurnRecord }> {
	const res = await hubFetch(path, key, {
		method: "POST",
		headers: { "Content-Type": "application/json" },
		body: JSON.stringify({ ...body, stream: true }),
		signal,
	});
	if (!res.body) throw new Error("hub returned empty stream");

	const decoder = new TextDecoder();
	let buf = "";
	let accumText = "";
	let completed: { session: HubSessionSummary; turn: HubTurnRecord } | undefined;

	const handleLine = (line: string) => {
		const trimmed = line.trim();
		if (!trimmed) return;
		let ev: Record<string, unknown>;
		try {
			ev = JSON.parse(trimmed) as Record<string, unknown>;
		} catch {
			return;
		}
		if (ev.event === "step_update" && ev.step_update && typeof ev.step_update === "object") {
			const su = ev.step_update as { step_type?: string; text_delta?: string; state?: string };
			if (su.step_type === "agent_response" && su.text_delta) {
				accumText += su.text_delta;
				onUpdate?.({ content: [{ type: "text", text: accumText.slice(-1500) }] });
			} else if (su.step_type && su.step_type !== "user_input" && su.state === "ACTIVE") {
				onUpdate?.({ content: [{ type: "text", text: `hub agy: ${su.step_type}…` }] });
			}
		} else if (ev.event === "turn_complete" && ev.session && ev.turn) {
			completed = {
				session: ev.session as HubSessionSummary,
				turn: ev.turn as HubTurnRecord,
			};
		}
	};

	const reader = res.body.getReader();
	while (true) {
		const { done, value } = await reader.read();
		if (done) break;
		buf += decoder.decode(value, { stream: true });
		let nl = buf.indexOf("\n");
		while (nl !== -1) {
			handleLine(buf.slice(0, nl));
			buf = buf.slice(nl + 1);
			nl = buf.indexOf("\n");
		}
	}
	if (buf.trim()) handleLine(buf);
	if (!completed) {
		throw new Error("hub agy stream ended before turn_complete");
	}
	return completed;
}

function formatUsd(cost: number | undefined): string {
	const c = cost ?? 0;
	if (!Number.isFinite(c) || c <= 0) return "$0.00";
	if (c < 0.01) return `$${c.toFixed(4)}`;
	return `$${c.toFixed(2)}`;
}

function formatSessionLine(s: HubSessionSummary): string {
	const pct = Math.round(s.cache_hit_percent ?? 0);
	return `  ${s.id}  ${s.status}  ${s.model} (${s.effort})  ${s.turns_count}t  cache ${pct}%  ${formatUsd(s.cost_usd)}  ${s.workspace_kind}:${s.cwd}${s.title ? `  ${s.title}` : ""}`;
}

function formatStatus(info: HubInfo): string {
	const lines: string[] = [];
	const state = !info.available ? "agy not installed" : !info.signed_in ? "not signed in" : "ready";
	lines.push(`hub agy on ${info.host ?? "?"}: ${state}${info.detail ? ` (${info.detail})` : ""}`);
	lines.push(`default: ${info.default_model ?? DEFAULT_MODEL} (${info.default_effort ?? "high"})`);
	if (info.models?.length) {
		lines.push("", "models:");
		for (const m of info.models) {
			lines.push(`  ${m.id} (${(m.efforts ?? []).join(",") || "default"})`);
		}
	}
	if (info.quota) {
		lines.push("", `quota: ${info.quota.plan_tier ?? "?"}${info.quota.email ? ` · ${info.quota.email}` : ""}`);
		for (const [k, b] of Object.entries(info.quota.buckets ?? {})) {
			if (b.disabled) continue;
			const left = b.remaining_fraction !== undefined ? `${Math.round(b.remaining_fraction * 100)}% left` : b.remaining_amount !== undefined ? `${b.remaining_amount} left` : "?";
			lines.push(`  ${k}: ${left}`);
		}
	}
	lines.push("", `sessions: ${info.sessions?.length ?? 0}`);
	for (const s of info.sessions ?? []) {
		lines.push(formatSessionLine(s));
	}
	return lines.join("\n");
}

export default function (pi: ExtensionAPI) {
	const z = pi.zod;
	pi.registerTool({
		name: "agy",
		label: "agy",
		description:
			"Talk to Google's Antigravity CLI (agy) as a terminal agent — prefers the hub's /v1/agy session bridge (one Google sign-in across all devices, persistent multi-turn sessions with warm prompt cache, automatic workspace sync/diff/pull) and falls back to local agy when the hub is unreachable. agy runs unmodified with its own tools. Pass `session` to continue a back-and-forth conversation; use `action: 'status' | 'sessions' | 'diff' | 'pull' | 'close'` to discover sessions or pull agy's edits.",
		parameters: z.object({
			action: z.enum(["talk", "status", "sessions", "diff", "pull", "close"]).optional().describe("Operation (default 'talk')."),
			task: z.string().optional().describe("Instructions or follow-up message for agy (required for action 'talk')."),
			session: z.string().optional().describe("Hub session id to continue back-and-forth, diff, pull, or close."),
			conversation: z.string().optional().describe("Alias for session (on hub) or conversation_id (local agy)."),
			model: z.string().optional().describe(`Base model id without effort suffix. Default ${DEFAULT_MODEL}.`),
			effort: z.enum(["low", "medium", "high", "xhigh", "max"]).optional().describe("Override the session's thinking level."),
			mode: z.enum(["auto", "accept-edits", "plan"]).optional().describe("agy execution mode."),
			title: z.string().optional().describe("Optional title when starting a new hub session."),
			sync: z.boolean().optional().describe("Managed workspace sync: true forces upload even on hub host; false starts empty remotely."),
		}),
		async execute(_toolCallId, params, signal, onUpdate, ctx) {
			const action = params.action ?? "talk";
			const key = hubApiKey();
			const info = await discoverHub(key, action === "status");
			const hubReady = Boolean(key && info?.available && info?.signed_in);

			if (action !== "talk") {
				if (!key) throw new Error("no hub key found in CLIPROXY_API_KEY or ~/.config/cliproxy/api-key");
				if (action === "status") {
					if (!info) throw new Error(`cannot reach hub agy at ${hubBaseUrl()}/v1/agy`);
					return { content: [{ type: "text", text: formatStatus(info) }], details: { backend: "hub", info } };
				}
				if (action === "sessions") {
					const res = await hubFetch("/v1/agy/sessions", key, { signal });
					const data = (await res.json()) as { sessions?: HubSessionSummary[] };
					const list = data.sessions ?? [];
					const text = list.length ? list.map(formatSessionLine).join("\n") : "no sessions";
					return { content: [{ type: "text", text }], details: { backend: "hub", sessions: list } };
				}
				const sid = (params.session ?? params.conversation ?? "").trim();
				if (!sid) throw new Error(`action '${action}' requires a session id`);
				if (action === "diff") {
					const res = await hubFetch(`/v1/agy/sessions/${sid}/diff?format=patch`, key, { signal });
					const patch = await res.text();
					return { content: [{ type: "text", text: patch || "(no changes)" }], details: { backend: "hub", session: sid } };
				}
				if (action === "close") {
					await hubFetch(`/v1/agy/sessions/${sid}`, key, { method: "DELETE", signal });
					return { content: [{ type: "text", text: `closed hub agy session ${sid}` }], details: { backend: "hub", session: sid } };
				}
				if (action === "pull") {
					const sessRes = await hubFetch(`/v1/agy/sessions/${sid}`, key, { signal });
					const { session } = (await sessRes.json()) as { session: HubSessionSummary };
					const root = await gitToplevel(ctx.cwd);
					if (!root) throw new Error(`pull requires a git repository (cwd: ${ctx.cwd})`);
					if (session.workspace_kind === "host" && isSameHost(info?.host)) {
						const sessRoot = existsSync(session.cwd) ? await gitToplevel(session.cwd) : null;
						if (sessRoot === root) {
							return {
								content: [{ type: "text", text: `session ${sid} worked directly in ${session.cwd} on this host; edits are already in place.` }],
								details: { backend: "hub", session: sid, applied: false },
							};
						}
					}
					const diffRes = await hubFetch(`/v1/agy/sessions/${sid}/diff?format=patch`, key, { signal });
					const patch = await diffRes.text();
					if (!patch.trim()) {
						return { content: [{ type: "text", text: `session ${sid} has no changes to pull.` }], details: { backend: "hub", session: sid, applied: false } };
					}
					const applyProc = Bun.spawn(["git", "-C", root, "apply"], { stdin: new Response(patch), stdout: "pipe", stderr: "pipe", signal });
					const applyErr = await new Response(applyProc.stderr).text();
					if ((await applyProc.exited) !== 0) {
						throw new Error(`git apply failed: ${applyErr.trim()}`);
					}
					const statProc = Bun.spawn(["git", "-C", root, "apply", "--stat"], { stdin: new Response(patch), stdout: "pipe", stderr: "ignore", signal });
					const statOut = (await new Response(statProc.stdout).text()).trim();
					return {
						content: [{ type: "text", text: `Applied changes from session ${sid} to ${root}:\n${statOut}` }],
						details: { backend: "hub", session: sid, applied: true },
					};
				}
			}

			const task = params.task?.trim() ?? "";
			if (!task) throw new Error("task is required for action 'talk'");

			if (hubReady && key && info) {
				const model = params.model?.trim() || info.default_model || DEFAULT_MODEL;
				const offered = info.models?.find(m => m.id === model)?.efforts;
				const effort = clamp(params.effort ?? fromThinking(pi.getThinkingLevel()), offered);
				const sid = (params.session ?? params.conversation ?? "").trim();

				onUpdate?.({
					content: [{ type: "text", text: `hub agy ${model} (${effort})${sid ? ` · session ${sid}` : ""} working…` }],
					details: { backend: "hub", model, effort, session: sid || undefined },
				});

				let outcome: { session: HubSessionSummary; turn: HubTurnRecord };
				if (sid) {
					const body: Record<string, unknown> = { prompt: task, model, effort };
					if (params.mode) body.mode = params.mode;
					outcome = await streamHubTurn(`/v1/agy/sessions/${sid}/turns`, body, key, signal, onUpdate);
				} else {
					const same = isSameHost(info.host);
					const useHostCwd = same && params.sync !== true;
					const repoRoot = useHostCwd ? null : await gitToplevel(ctx.cwd);
					const shouldSync = !useHostCwd && (params.sync === true || (params.sync !== false && repoRoot !== null));

					if (shouldSync) {
						const createBody: Record<string, unknown> = { model, effort };
						if (params.mode) createBody.mode = params.mode;
						if (params.title) createBody.title = params.title;
						const createRes = await hubFetch("/v1/agy/sessions", key, {
							method: "POST",
							headers: { "Content-Type": "application/json" },
							body: JSON.stringify(createBody),
							signal,
						});
						const { session } = (await createRes.json()) as { session: HubSessionSummary };
						onUpdate?.({ content: [{ type: "text", text: `syncing workspace to hub agy session ${session.id}…` }] });
						await uploadWorkspace(session.id, repoRoot ?? ctx.cwd, key, signal);
						const turnBody: Record<string, unknown> = { prompt: task, model, effort };
						if (params.mode) turnBody.mode = params.mode;
						outcome = await streamHubTurn(`/v1/agy/sessions/${session.id}/turns`, turnBody, key, signal, onUpdate);
					} else {
						const createBody: Record<string, unknown> = { prompt: task, model, effort };
						if (useHostCwd) createBody.cwd = ctx.cwd;
						if (params.mode) createBody.mode = params.mode;
						if (params.title) createBody.title = params.title;
						outcome = await streamHubTurn("/v1/agy/sessions", createBody, key, signal, onUpdate);
					}
				}

				const { session, turn } = outcome;
				if (turn.status !== "SUCCESS") {
					const denied = turn.denied_actions ? ` (denied: ${JSON.stringify(turn.denied_actions)})` : "";
					throw new Error(`hub agy ${turn.status} [session ${session.id}]: ${turn.error ?? "no error message"}${denied}`);
				}
				const cachePct = Math.round(turn.cache_hit_percent ?? session.cache_hit_percent ?? 0);
				const costStr = session.turns_count > 1 ? `${formatUsd(turn.cost_usd)} (${formatUsd(session.cost_usd)} total)` : formatUsd(turn.cost_usd);
				const changed = turn.changed_files?.length ? ` · ${turn.changed_files.length} changed (${turn.changed_files.slice(0, 5).join(", ")}${turn.changed_files.length > 5 ? ", …" : ""})` : "";
				const footer = `\n\n[hub agy · session ${session.id} · ${turn.model} (${turn.effort}) · cache ${cachePct}% · ${costStr}${changed}]`;
				return {
					content: [{ type: "text", text: (turn.response ?? "").trim() + footer }],
					details: {
						backend: "hub",
						session: session.id,
						conversation: turn.conversation_id,
						model: turn.model,
						effort: turn.effort,
						cacheHitPercent: turn.cache_hit_percent,
						costUsd: turn.cost_usd,
						sessionCostUsd: session.cost_usd,
						changedFiles: turn.changed_files,
					},
				};
			}

			if (process.env.AGY_MODE === "hub") {
				throw new Error(`hub agy is unavailable at ${hubBaseUrl()}/v1/agy (AGY_MODE=hub disables local fallback)`);
			}

			const model = params.model?.trim() || DEFAULT_MODEL;
			const effort = clamp(params.effort ?? fromThinking(pi.getThinkingLevel()), (await loadLocalEfforts()).get(model));
			const conv = (params.conversation ?? params.session)?.trim();
			onUpdate?.({ content: [{ type: "text", text: `agy ${model} (${effort}) working locally…` }], details: { backend: "local", model, effort } });

			const args = [AGY, "--model", model, "--effort", effort, "--dangerously-skip-permissions", "--output-format", "json"];
			if (params.mode) args.push("--mode", params.mode);
			if (conv) args.push("--conversation", conv);
			args.push("-p", task);
			const proc = Bun.spawn(args, { cwd: ctx.cwd, stdin: "ignore", stdout: "pipe", stderr: "pipe", signal });
			const [stdout, stderr] = await Promise.all([new Response(proc.stdout).text(), new Response(proc.stderr).text()]);
			await proc.exited;

			let result: { status?: string; response?: string; error?: string; conversation_id?: string; denied_actions?: unknown[] };
			try {
				result = JSON.parse(stdout);
			} catch {
				throw new Error(`agy exited ${proc.exitCode}: ${(stderr || stdout).trim().slice(-2000)}`);
			}
			if (result.status !== "SUCCESS") {
				throw new Error(`agy ${result.status ?? "failed"}: ${result.error ?? stderr.trim().slice(-2000)}`);
			}
			const footer = `\n\n[agy ${model} (${effort}), conversation ${result.conversation_id}]`;
			return {
				content: [{ type: "text", text: (result.response ?? "").trim() + footer }],
				details: { backend: "local", model, effort, conversation: result.conversation_id },
			};
		},
	});
}