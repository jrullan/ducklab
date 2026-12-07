/**
 * Ducklings — the fleet, and the endpoints it is reached through (08 §4.8).
 *
 * The premise of the project is comparing models, so being unable to add one
 * without hand-editing a TOML file and restarting the engine was the gap that
 * mattered most on this page.
 *
 * There is no field for an API key and there will not be one. A provider
 * records the *name* of an environment variable; the engine reads the value at
 * call time (I10). This page can therefore say "this needs OPENROUTER_API_KEY
 * and it is not set" without a key ever passing through it.
 */

import { useCallback, useEffect, useState } from "react";
import type { Duckling, EngineClient, ModelEndpoint, ProviderLogin, ProviderView } from "../api/client";
import { StatusChip } from "../components/StatusChip";
import { DuckAvatar } from "../components/DuckAvatar";
import { money } from "../lib/format";
import { assignDucklingColors } from "../lib/colors";
import { SideDrawer } from "../components/SideDrawer";

// Declared capabilities on a duckling, not seat assignments. The Roster board
// remains the only surface that chooses who occupies a seat.
const ROLES = ["architect", "implementer", "reviewer", "judge", "triager", "scribe"] as const;

// Keep this endpoint test in step with Roster: LAN servers are local too.
const isLocalProviderUrl = (baseUrl: string): boolean =>
  /^(https?:\/\/)?(localhost|127\.|0\.0\.0\.0|10\.|192\.168\.|172\.(1[6-9]|2\d|3[01])\.|\[::1\]|[^/]*\.local\b)/i.test(baseUrl);
const concurrentRuns = (n: number): string => `${n} concurrent ${n === 1 ? "run" : "runs"}`;
const providerCap = (provider: ProviderView): { value: number; origin?: string } => {
  if (provider.max_concurrent && provider.max_concurrent > 0) return { value: provider.max_concurrent };
  return isLocalProviderUrl(provider.base_url) ? { value: 1, origin: "local default" } : { value: 8, origin: "remote default" };
};
const backendHint = (provider: Pick<ProviderView, "id" | "base_url">): string | undefined => {
  const name = `${provider.id} ${provider.base_url}`;
  if (/llama[._-]?cpp/i.test(name)) return "llama.cpp servers typically seat 1";
  if (/vllm/i.test(name)) return "vLLM handles several";
  return undefined;
};
const isOpenRouterProvider = (provider?: ProviderView): boolean => {
  if (!provider) return false;
  try {
    return /(^|\.)openrouter\.ai$/i.test(new URL(provider.base_url).hostname);
  } catch {
    return false;
  }
};
const policyLabel = (
  value: boolean | undefined,
  unknown: string,
  yes = "yes",
  no = "no",
): string => value === undefined ? unknown : value ? yes : no;

/**
 * `projectId` remains in the public props for callers that render the fleet
 * inside the settings shell. Seat state belongs exclusively to the Roster
 * board, so this room intentionally does not read or write it.
 */
export function Ducklings({ client, only, projectId }: {
  client: EngineClient;
  projectId: string;
  /** Render one slice: "ducklings" (the member cards) or "providers" (the
   * plumbing, its own section). Absent renders everything — the standalone
   * view's shape. */
  only?: "ducklings" | "providers";
}) {
  void projectId;
  const [ducklings, setDucklings] = useState<Duckling[]>([]);
  const [providers, setProviders] = useState<ProviderView[]>([]);
  const [failure, setFailure] = useState<string | null>(null);
  const [editing, setEditing] = useState<string | null>(null);
  // One colour per duckling, decided from the fleet rather than from whatever
  // list a view had to hand. Computed once per render, not once per card.
  const colors = assignDucklingColors(ducklings);

  const load = useCallback(() => {
    Promise.resolve()
      .then(() => Promise.all([client.ducklings(), client.providers()]))
      .then(([d, p]) => {
        setDucklings(d);
        setProviders(p);
      })
      .catch((err) => setFailure(err instanceof Error ? err.message : String(err)));
  }, [client]);

  useEffect(load, [load]);

  // One place for "it worked" and "it did not", so no caller has to remember
  // to both clear the error and reload.
  const done = (err?: unknown) => {
    setFailure(err ? (err instanceof Error ? err.message : String(err)) : null);
    if (!err) {
      setEditing(null);
      load();
    }
  };

  return (
    <div data-testid="ducklings-view" className="space-y-4 p-4">
      {failure && editing === null && (
        <p className="text-critical" data-testid="fleet-error">
          {failure}
        </p>
      )}

      {(only === undefined || only === "providers") && (
        <ProviderSection client={client} providers={providers} onDone={done} />
      )}

      {(only === undefined || only === "ducklings") && (
      <section className="rounded-card border border-hairline p-3">
        <div className="mb-2 flex items-center gap-2">
          <h3 className="text-ink">Ducklings</h3>
          <button
            type="button"
            onClick={() => setEditing(editing === "" ? null : "")}
            data-testid="duckling-add"
            disabled={providers.length === 0}
            className="ml-auto rounded border border-hairline px-2 py-0.5 text-xs disabled:opacity-40"
          >
            Add duckling
          </button>
        </div>
        {providers.length === 0 && (
          // Said, rather than left as a disabled button with no explanation.
          <p className="mb-2 text-sm text-ink-muted">
            Add a provider first — a duckling is a model reached through one.
          </p>
        )}

        {ducklings.length === 0 ? (
          <p className="text-sm text-ink-muted">None configured.</p>
        ) : (
          <div className="grid gap-3 [grid-template-columns:repeat(auto-fill,minmax(270px,1fr))]" data-testid="ducklings">
            {ducklings.map((d) =>
              <DucklingCard
                key={d.id}
                duckling={d}
                roster={ducklings.map((x) => x.id)}
                color={colors[d.id]}
                provider={providers.find((p) => p.id === d.provider)}
                onEdit={() => { setFailure(null); setEditing(d.id); }}
                onRemove={() => void client.ducklingRemove(d.id).then(() => done()).catch(done)}
                onSaved={done}
                client={client}
              />,
            )}
          </div>
        )}
      </section>
      )}

      {editing !== null && (
        <SideDrawer
          title={editing === "" ? "Add duckling" : `Edit ${editing}`}
          subtitle="Model identity and capabilities belong here; seat assignments remain in Flock."
          onClose={() => setEditing(null)}
          testId="duckling-edit-inplace"
        >
          {failure && <p role="alert" className="text-critical">{failure}</p>}
          <DucklingForm
            key={editing}
            client={client}
            providers={providers}
            existing={ducklings.find((d) => d.id === editing)}
            fleet={ducklings}
            onDone={done}
            onCancel={() => setEditing(null)}
          />
        </SideDrawer>
      )}

    </div>
  );
}


function DucklingCard({
  duckling: d,
  roster,
  color,
  provider,
  onEdit,
  onRemove,
  onSaved,
  client,
}: {
  duckling: Duckling;
  roster: string[];
  color?: string;
  provider?: ProviderView;
  onEdit: () => void;
  onRemove: () => void;
  onSaved: () => void;
  client: EngineClient;
}) {
  const [testing, setTesting] = useState(false);
  const [result, setResult] = useState<string | null>(null);
  const [notesOpen, setNotesOpen] = useState(false);
  const [notesDraft, setNotesDraft] = useState("");
  const [notesBusy, setNotesBusy] = useState(false);

  // The only way to find out a duckling answers at all before committing a run
  // to it. A hosted model with an unset key looks identical to a working one
  // until something actually calls it.
  const onTest = () => {
    setTesting(true);
    setResult(null);
    client
      .ducklingTest(d.id, "Reply with exactly: OK")
      .then((r) =>
        setResult(
          `${r.text.trim().slice(0, 80)}  (${r.prompt_tokens ?? 0} in, ${r.completion_tokens ?? 0} out, $${(r.cost_usd ?? 0).toFixed(4)})`,
        ),
      )
      .catch((err) => setResult(err instanceof Error ? err.message : String(err)))
      .finally(() => setTesting(false));
  };

  return (
    <div
      className="rounded-card border p-3"
      // The fleet colour, worn on the card itself: the same identity the
      // avatar and every run lane use, so "orange is pato-atom" is learnable
      // from the roster page too.
      style={{ borderColor: color ?? "var(--border)" }}
      data-testid={`duckling-card-${d.id}`}
    >
      {/* In the settings column the cards are narrower than they were as a
          full page: a long id pushed Edit/Test/Remove out through the card
          edge. The name truncates, the buttons wrap under it if they must. */}
      <header className="flex flex-wrap items-center gap-2">
        <DuckAvatar id={d.id} roster={roster} color={color} />
        <span className="text-md min-w-0 flex-1 truncate" title={d.id}>{d.id}</span>
        <span className="flex shrink-0 gap-1">
          <button
            type="button"
            onClick={onEdit}
            data-testid={`duckling-edit-${d.id}`}
            className="rounded border border-hairline px-2 py-0.5 text-xs"
          >
            Edit
          </button>
          <button
            type="button"
            onClick={onTest}
            disabled={testing}
            data-testid={`duckling-test-${d.id}`}
            title="Send one short prompt and report what came back"
            className="rounded border border-hairline px-2 py-0.5 text-xs disabled:opacity-40"
          >
            {testing ? "…" : "Test"}
          </button>
          <button
            type="button"
            onClick={onRemove}
            data-testid={`duckling-remove-${d.id}`}
            className="rounded border border-hairline px-2 py-0.5 text-xs"
          >
            Remove
          </button>
        </span>
      </header>
      <dl className="mt-2 text-sm text-ink-secondary">
        <div className="flex justify-between gap-2"><dt className="shrink-0">provider</dt><dd className="min-w-0 break-all text-right">{d.provider}</dd></div>
        <div className="flex justify-between gap-2"><dt className="shrink-0">model</dt><dd className="min-w-0 break-all text-right font-mono">{d.model}</dd></div>
        {d.openrouter_provider && (
          <div className="flex justify-between gap-2"><dt className="shrink-0">OpenRouter endpoint</dt><dd className="min-w-0 break-all text-right font-mono">{d.openrouter_provider}</dd></div>
        )}
        <div className="flex justify-between">
          <dt>tools</dt>
          <dd>{d.caps?.native_tools ? "native" : "text protocol"}</dd>
        </div>
        <div className="flex justify-between">
          <dt>context</dt>
          <dd className="tabular-nums">{(d.caps?.context_tokens ?? 0).toLocaleString()}</dd>
        </div>
        <div className="flex justify-between">
          <dt>cost / Mtok out</dt>
          <dd className="tabular-nums">{money(d.cost?.output_per_mtok ?? 0)}</dd>
        </div>
        {/* Shown on the card, not only in the edit form: whether a duckling
            spends its reply budget on thinking is the first thing to check when
            a run burns tokens and writes nothing, and 8192 is a cap someone set
            by not setting it. */}
        <div className="flex justify-between">
          <dt>max tokens / reply</dt>
          <dd className="tabular-nums">
            {d.params?.max_tokens
              ? d.params.max_tokens.toLocaleString()
              : "8,192 (default)"}
          </dd>
        </div>
        <div className="flex justify-between">
          <dt>thinking</dt>
          <dd
            className={d.params?.disable_thinking && d.caps?.thinking_control === "mandatory" ? "text-critical" : undefined}
            title={d.caps?.thinking_control_note}
          >
            {!d.params?.disable_thinking
              ? "as the model sends it"
              : d.caps?.thinking_control === "disabled"
                ? "disabled (verified)"
                : d.caps?.thinking_control === "mandatory"
                  ? "mandatory — kept visible"
                  : "disable requested — unverified"}
          </dd>
        </div>
      </dl>
      {/* The person's own knowledge about this model — "fabricates gate
          state as reviewer", "great at pixel-level UI" — kept where the
          seat-picking happens. PUT replaces the whole duckling, so the save
          rebuilds the full body from the card: a notes edit must never wipe
          a cap or a cost. */}
      {notesOpen ? (
        <div className="mt-2 space-y-1" data-testid={`duckling-notes-editor-${d.id}`}>
          <textarea
            value={notesDraft}
            onChange={(e) => setNotesDraft(e.target.value)}
            rows={3}
            placeholder="notes about this duckling — what you learned running it"
            className="w-full rounded border border-hairline bg-surface2 px-2 py-1 text-xs"
          />
          <div className="flex gap-2">
            <button
              type="button"
              data-testid={`duckling-notes-save-${d.id}`}
              disabled={notesBusy}
              onClick={() => {
                setNotesBusy(true);
                void client
                  .ducklingSet(d.id, {
                    provider: d.provider,
                    model: d.model,
                    roles: d.roles ?? [],
                    notes: notesDraft.trim(),
                    params: d.params ?? {},
                    color: d.color ?? 0,
                    caps: {
                      native_tools: d.caps?.native_tools ?? false,
                      context_tokens: d.caps?.context_tokens ?? 0,
                      vision: d.caps?.vision,
                    },
                    cost: {
                      input_per_mtok: d.cost?.input_per_mtok ?? 0,
                      output_per_mtok: d.cost?.output_per_mtok ?? 0,
                    },
                  })
                  .then(() => {
                    setNotesOpen(false);
                    onSaved();
                  })
                  .catch(() => {})
                  .finally(() => setNotesBusy(false));
              }}
              className="rounded border border-hairline px-2 py-0.5 text-xs disabled:opacity-40"
            >
              {notesBusy ? "Saving…" : "Save notes"}
            </button>
            <button type="button" onClick={() => setNotesOpen(false)} className="text-xs text-ink-muted underline">
              cancel
            </button>
          </div>
        </div>
      ) : (
        <div className="mt-2" data-testid={`duckling-notes-${d.id}`}>
          {d.notes && (
            // Field notes, visually set apart from the spec rows above: an
            // inset panel with its own label. Same tone as the notes editor,
            // so what you type and what you read look like the same thing.
            <div className="mt-2 rounded bg-surface2 p-2">
              <div className="mb-1 text-[10px] uppercase tracking-wide text-ink-muted">field notes</div>
              <p className="whitespace-pre-wrap text-xs italic text-ink-secondary">{d.notes}</p>
            </div>
          )}
          <button
            type="button"
            data-testid={`duckling-notes-edit-${d.id}`}
            onClick={() => {
              setNotesDraft(d.notes ?? "");
              setNotesOpen(true);
            }}
            className="text-xs text-ink-muted underline"
          >
            {d.notes ? "edit notes" : "add notes"}
          </button>
        </div>
      )}
      {/* A duckling whose provider has no key will fail on its first call.
          Said here, where someone is choosing which one to run. */}
      {provider && provider.api_key_env && !provider.key_present && (
        <div className="mt-2">
          <StatusChip role="critical" label={`${provider.api_key_env} not set`} />
        </div>
      )}
      {provider?.sign_in && !provider.sign_in.signed_in && (
        <div className="mt-2">
          <StatusChip role="critical" label={`${provider.id} not signed in`} />
        </div>
      )}
      {(d.cost?.output_per_mtok ?? 0) === 0 && (
        <div className="mt-2">
          <StatusChip role="good" label={provider?.kind === "codex" ? "subscription — no per-token cost" : "local — no USD cost"} />
        </div>
      )}
      {result && (
        <p className="mt-2 break-words text-xs text-ink-secondary" data-testid={`duckling-result-${d.id}`}>
          {result}
        </p>
      )}
    </div>
  );
}

function ProviderSection({
  client,
  providers,
  onDone,
}: {
  client: EngineClient;
  providers: readonly ProviderView[];
  onDone: (err?: unknown) => void;
}) {
  const [open, setOpen] = useState(false);
  const [id, setId] = useState("");
  const [url, setUrl] = useState("");
  const [keyEnv, setKeyEnv] = useState("");
  const [maxConcurrent, setMaxConcurrent] = useState("");
  const [kind, setKind] = useState("openai");
  const subscription = kind === "codex";

  const edit = (provider: ProviderView) => {
    setId(provider.id);
    setKind(provider.kind || "openai");
    setUrl(provider.base_url);
    setKeyEnv(provider.api_key_env ?? "");
    setMaxConcurrent(provider.max_concurrent ? String(provider.max_concurrent) : "");
    setOpen(true);
  };

  const save = () => {
    const existing = providers.find((p) => p.id === id.trim());
    const { max_concurrent: _oldMaxConcurrent, ...existingWithoutMax } = existing ?? {};
    const max = Number(maxConcurrent) || 0;
    void client
      .providerSet(id.trim(), {
        ...existingWithoutMax,
        // A subscription has one address and no key; the engine fills it.
        base_url: subscription ? (existing?.base_url ?? "") : url.trim(),
        api_key_env: subscription ? "" : keyEnv.trim(),
        kind: existing?.kind ?? kind,
        ...(existing || max > 0 ? { max_concurrent: max } : {}),
      })
      .then(() => {
        setOpen(false);
        setId("");
        setUrl("");
        setKeyEnv("");
        setMaxConcurrent("");
        setKind("openai");
        onDone();
      })
      .catch(onDone);
  };

  return (
    <section className="rounded-card border border-hairline p-3">
      <div className="mb-2 flex items-center gap-2">
        <h3 className="text-ink">Providers</h3>
        <button
          type="button"
          onClick={() => setOpen((v) => !v)}
          data-testid="provider-add"
          className="ml-auto rounded border border-hairline px-2 py-0.5 text-xs"
        >
          Add provider
        </button>
      </div>

      {open && (
        <SideDrawer title={providers.some((p) => p.id === id) ? `Edit ${id}` : "Add provider"} subtitle="Configure the endpoint Ducklab uses to reach one or more ducklings." onClose={() => setOpen(false)} testId="provider-form">
        <div className="flex flex-col gap-3">
          <input
            aria-label="provider id"
            data-testid="provider-id"
            placeholder="openrouter"
            value={id}
            onChange={(e) => setId(e.target.value)}
            className="w-full rounded border border-hairline bg-surface2 px-2 py-1 text-sm"
          />
          <select
            aria-label="provider kind"
            data-testid="provider-kind"
            value={kind}
            disabled={providers.some((p) => p.id === id.trim())}
            onChange={(e) => setKind(e.target.value)}
            className="w-full rounded border border-hairline bg-surface2 px-2 py-1 text-sm"
          >
            <option value="openai">OpenAI-compatible endpoint (API key)</option>
            <option value="anthropic">Anthropic (API key)</option>
            <option value="codex">ChatGPT / Codex subscription (sign-in)</option>
          </select>
          {subscription ? (
            <p className="text-xs text-ink-muted" data-testid="provider-codex-note">
              Uses your ChatGPT plan's Codex allowance instead of a key. After saving, sign in from a
              terminal: <code className="font-mono">ducklab provider login {id.trim() || "<id>"}</code>.
              Runs on it cost no dollars but spend the plan's usage windows; when one runs out the run
              pauses, and the reason says when the window resets — resume it after that.
            </p>
          ) : (<>
          <input
            aria-label="base url"
            data-testid="provider-url"
            placeholder="https://openrouter.ai/api/v1"
            value={url}
            onChange={(e) => setUrl(e.target.value)}
            className="w-full rounded border border-hairline bg-surface2 px-2 py-1 text-sm"
          />
          <input
            aria-label="api key environment variable"
            data-testid="provider-key-env"
            placeholder="OPENROUTER_API_KEY"
            value={keyEnv}
            onChange={(e) => setKeyEnv(e.target.value)}
            className="w-full rounded border border-hairline bg-surface2 px-2 py-1 text-sm"
          />
          </>)}
          <label className="flex flex-col gap-1 text-xs text-ink-muted">
            concurrent runs this endpoint will seat at once (blank = 1 local / 8 remote)
            <input
              aria-label="concurrent runs this endpoint will seat at once"
              data-testid="provider-max-concurrent"
              type="number"
              min="0"
              placeholder={isLocalProviderUrl(url) ? "1" : "8"}
              value={maxConcurrent}
              onChange={(e) => setMaxConcurrent(e.target.value)}
              className="w-full rounded border border-hairline bg-surface2 px-2 py-1 text-sm text-ink"
            />
          </label>
          <button
            type="button"
            onClick={save}
            disabled={!id.trim() || (!subscription && !url.trim())}
            data-testid="provider-save"
            className="self-end rounded bg-ink px-3 py-1.5 text-sm text-page disabled:opacity-40"
          >
            Save
          </button>
          <p className="text-xs text-ink-muted">
            That last field is the <em>name</em> of an environment variable, not a key. Ducklab
            never stores or transmits the key itself — the engine reads that variable when it makes
            a call. Leave it empty for a local server that needs none.
          </p>
          <p className="text-xs text-ink-muted">
            Blank uses the conservative engine default: 1 local or 8 remote.
            {backendHint({ id, base_url: url }) && ` ${backendHint({ id, base_url: url })}.`}
          </p>
        </div></SideDrawer>
      )}

      {providers.length === 0 ? (
        <p className="text-sm text-ink-muted">None configured.</p>
      ) : (
        <ul className="space-y-1">
          {providers.map((p) => (
            <li
              key={p.id}
              data-testid={`provider-row-${p.id}`}
              className="flex flex-wrap items-center gap-2 p-1"
            >
              <span className="text-ink">{p.id}</span>
              <span className="font-mono text-xs text-ink-muted">{p.base_url}</span>
              {p.sign_in ? (
                <StatusChip
                  role={p.sign_in.signed_in ? "good" : "critical"}
                  label={
                    p.sign_in.signed_in
                      ? `signed in${p.sign_in.plan ? ` · ${p.sign_in.plan}` : ""}`
                      : p.sign_in.problem
                        ? "sign-in stopped working — sign in again"
                        : `not signed in — ducklab provider login ${p.id}`
                  }
                />
              ) : p.api_key_env ? (
                <StatusChip
                  role={p.key_present ? "good" : "critical"}
                  label={p.key_present ? `${p.api_key_env} set` : `${p.api_key_env} not set`}
                />
              ) : (
                <span className="text-xs text-ink-muted">no key needed</span>
              )}
              {p.in_use && p.in_use.length > 0 && (
                <span className="text-xs text-ink-muted">used by {p.in_use.join(", ")}</span>
              )}
              <span className="text-xs text-ink-muted">
                {(() => {
                  const cap = providerCap(p);
                  return cap.origin ? `${cap.value} at a time — ${cap.origin}` : concurrentRuns(cap.value);
                })()}
              </span>
              {backendHint(p) && <span className="text-xs text-ink-muted">{backendHint(p)}</span>}
              {p.sign_in && <SubscriptionSignIn client={client} provider={p} onDone={onDone} />}
              <button
                type="button"
                data-testid={`provider-edit-${p.id}`}
                onClick={() => edit(p)}
                className="rounded border border-hairline px-2 py-0.5 text-xs"
              >
                Edit
              </button>
              <button
                type="button"
                data-testid={`provider-remove-${p.id}`}
                onClick={() => void client.providerRemove(p.id).then(() => onDone()).catch(onDone)}
                className="ml-auto rounded border border-hairline px-2 py-0.5 text-xs"
              >
                Remove
              </button>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}

// SubscriptionSignIn runs a codex provider's sign-in from the desktop: the
// engine hands out a page and a one-time code, the person approves it in a
// browser, and this polls until the engine has the tokens.
function SubscriptionSignIn({
  client,
  provider,
  onDone,
}: {
  client: EngineClient;
  provider: ProviderView;
  onDone: (err?: unknown) => void;
}) {
  const [login, setLogin] = useState<ProviderLogin | null>(null);
  const [error, setError] = useState<string | null>(null);
  const pending = login?.status === "pending";

  useEffect(() => {
    if (!pending) return;
    const timer = window.setInterval(() => {
      void client
        .providerLoginStatus(provider.id)
        .then((next) => {
          if (next.status === "pending") return;
          setLogin(null);
          if (next.status === "failed") setError(next.error ?? "sign-in failed");
          onDone();
        })
        .catch((e) => setError(e instanceof Error ? e.message : String(e)));
    }, 2000);
    return () => window.clearInterval(timer);
  }, [pending, client, provider.id, onDone]);

  const start = () => {
    setError(null);
    void client
      .providerLoginStart(provider.id)
      .then(setLogin)
      .catch((e) => setError(e instanceof Error ? e.message : String(e)));
  };

  return (
    <span className="flex flex-wrap items-center gap-2" data-testid={`provider-signin-${provider.id}`}>
      {provider.sign_in?.signed_in ? (
        <button
          type="button"
          data-testid={`provider-logout-${provider.id}`}
          onClick={() => void client.providerLogout(provider.id).then(() => onDone()).catch(onDone)}
          className="rounded border border-hairline px-2 py-0.5 text-xs"
        >
          Sign out
        </button>
      ) : (
        <button
          type="button"
          data-testid={`provider-login-${provider.id}`}
          onClick={start}
          disabled={pending}
          className="rounded border border-hairline px-2 py-0.5 text-xs disabled:opacity-40"
        >
          Sign in
        </button>
      )}
      {pending && login && (
        <span className="text-xs text-ink-secondary" data-testid={`provider-login-code-${provider.id}`}>
          Open{" "}
          <a href={login.verification_url} target="_blank" rel="noreferrer" className="underline">
            {login.verification_url}
          </a>{" "}
          and enter <code className="font-mono text-ink">{login.user_code}</code> — waiting for approval…
        </span>
      )}
      {error && <span className="text-xs text-critical">{error}</span>}
    </span>
  );
}

// Cards display grouped token counts. Pasting a displayed limit back into
// the editor must never turn it into an unset value.
function tokenCount(input: string): number | null {
  const value = input.trim();
  if (!value) return null;
  if (!/^(?:\d+|\d{1,3}(?:,\d{3})+)$/.test(value)) return NaN;
  const count = Number(value.replace(/,/g, ""));
  return Number.isSafeInteger(count) && count > 0 ? count : NaN;
}

function DucklingForm({
  client,
  providers,
  existing,
  fleet = [],
  onDone,
  onCancel,
}: {
  client: EngineClient;
  providers: readonly ProviderView[];
  existing?: Duckling;
  /** The other ducklings, for the fallback pick. */
  fleet?: readonly Duckling[];
  onDone: (err?: unknown) => void;
  onCancel: () => void;
}) {
  const [id, setId] = useState(existing?.id ?? "");
  const [provider, setProvider] = useState(existing?.provider ?? providers[0]?.id ?? "");
  const [model, setModel] = useState(existing?.model ?? "");
  const [openRouterProvider, setOpenRouterProvider] = useState(existing?.openrouter_provider ?? "");
  const [modelEndpoints, setModelEndpoints] = useState<ModelEndpoint[]>([]);
  const [endpointFailure, setEndpointFailure] = useState("");
  const [endpointsLoading, setEndpointsLoading] = useState(false);
  const [endpointsLoaded, setEndpointsLoaded] = useState(false);
  const [tier, setTier] = useState(existing?.tier ?? "");
  const [roles, setRoles] = useState<string[]>(existing?.roles ?? []);
  const [contextTokens, setContextTokens] = useState(String(existing?.caps?.context_tokens || ""));
  const [nativeTools, setNativeTools] = useState(existing?.caps?.native_tools !== false);
  // Declared, not probed: a text-only model sent an image array gets a 400,
  // so the person states what their endpoint accepts. Off, a bug's
  // screenshots are withheld from this duckling's triage turns.
  const [vision, setVision] = useState<boolean | undefined>(existing?.caps?.vision);
  const [costIn, setCostIn] = useState(String(existing?.cost?.input_per_mtok ?? 0));
  const [costOut, setCostOut] = useState(String(existing?.cost?.output_per_mtok ?? 0));
  // How the model is asked to generate. The engine has accepted these all
  // along; the form sent no `params` at all, so they were reachable only by
  // hand-editing config.toml — and posting an empty params wiped whatever a
  // hand-edit had put there.
  const [maxTokens, setMaxTokens] = useState(
    existing?.params?.max_tokens != null ? String(existing.params.max_tokens) : "",
  );
  const [temperature, setTemperature] = useState(
    existing?.params?.temperature != null ? String(existing.params.temperature) : "",
  );
  const [disableThinking, setDisableThinking] = useState(
    existing?.params?.disable_thinking ?? false,
  );
  // 0 means "decide from the fleet". A duckling that picks a slot keeps it
  // wherever it appears, which is the whole point: a colour that changes
  // between runs cannot be learned.
  const [color, setColor] = useState(existing?.color ?? 0);
  // The declared stand-in for provider weather. "auto" is resolved from the
  // current Flock criteria and evidence only when a reseat is needed.
  const [fallback, setFallback] = useState(existing?.fallback ?? "");
  const providerDefinition = providers.find((item) => item.id === provider);
  const openRouter = isOpenRouterProvider(providerDefinition);
  const selectedEndpoint = modelEndpoints.find((item) => item.tag === openRouterProvider);

  // Endpoint discovery is keyed by the complete model slug and debounced so
  // typing "author/model" does not turn each keystroke into an API request.
  useEffect(() => {
    setModelEndpoints([]);
    setEndpointFailure("");
    setEndpointsLoaded(false);
    setEndpointsLoading(false);
    if (!openRouter || !model.includes("/")) return;
    let cancelled = false;
    const timer = window.setTimeout(() => {
      setEndpointsLoading(true);
      client.providerModelEndpoints(provider, model.trim())
        .then((items) => {
          if (!cancelled) {
            setModelEndpoints(items);
            setEndpointsLoaded(true);
          }
        })
        .catch((error) => {
          if (!cancelled) {
            setEndpointFailure(error instanceof Error ? error.message : String(error));
            setEndpointsLoaded(true);
          }
        })
        .finally(() => {
          if (!cancelled) setEndpointsLoading(false);
        });
    }, 300);
    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [client, model, openRouter, provider]);

  const chooseEndpoint = (tag: string) => {
    setOpenRouterProvider(tag);
    const endpoint = modelEndpoints.find((item) => item.tag === tag);
    if (endpoint) {
      setCostIn(String(endpoint.input_per_mtok));
      setCostOut(String(endpoint.output_per_mtok));
      if (!contextTokens && endpoint.context_tokens) setContextTokens(String(endpoint.context_tokens));
      if (!maxTokens && endpoint.max_output_tokens) setMaxTokens(String(endpoint.max_output_tokens));
    }
  };

  const replyLimit = tokenCount(maxTokens);
  const contextLimit = tokenCount(contextTokens);
  const invalidReply = Number.isNaN(replyLimit);
  const invalidContext = Number.isNaN(contextLimit);

  const save = () => {
    if (invalidReply || invalidContext) return;
    void client
      .ducklingSet(id.trim(), {
        provider,
        model: model.trim(),
        // Null deliberately clears a prior pin; omission would preserve it
        // under the engine's merge-patch contract.
        ...(openRouter || existing?.openrouter_provider
          ? { openrouter_provider: openRouter ? openRouterProvider || null : null }
          : {}),
        tier: tier || undefined,
        roles,
        // Empty means "do not send it": a temperature of 0 is a real choice and
        // an unset temperature is the endpoint's default, and collapsing the
        // two would silently change how every existing duckling generates.
        params: {
          max_tokens: replyLimit,
          temperature: temperature.trim() === "" ? null : Number(temperature),
          top_p: existing?.params?.top_p ?? null,
          disable_thinking: disableThinking,
          stop: existing?.params?.stop ?? null,
        },
        color,
        // Preserved, not re-collected: PUT replaces the whole duckling, and
        // the form used to silently wipe the fields it did not show.
        notes: existing?.notes ?? "",
        caps: {
          native_tools: nativeTools,
          context_tokens: contextLimit ?? 0,
          ...(vision === undefined ? {} : { vision }),
        },
        cost: { input_per_mtok: Number(costIn) || 0, output_per_mtok: Number(costOut) || 0 },
        fallback: fallback || undefined,
      })
      .then(() => onDone())
      .catch(onDone);
  };

  return (
    <div className="mb-3 space-y-2 rounded border border-hairline p-2" data-testid="duckling-form">
      <div className="grid gap-2 sm:grid-cols-3">
        <label className="flex flex-col gap-1 text-xs text-ink-secondary">
          Duckling name
          <input
            aria-label="duckling id"
            data-testid="duckling-id"
            placeholder="pato-sonnet"
            value={id}
            // The id is the name runs and reports are recorded under, so
            // changing it would orphan every measurement already taken.
            disabled={Boolean(existing)}
            onChange={(e) => setId(e.target.value)}
            className="rounded border border-hairline bg-surface2 px-2 py-1 text-sm text-ink disabled:opacity-60"
          />
        </label>
        <label className="flex flex-col gap-1 text-xs text-ink-secondary">
          Provider
          <select
            aria-label="provider"
            data-testid="duckling-provider"
            value={provider}
            onChange={(e) => {
              setProvider(e.target.value);
              if (!isOpenRouterProvider(providers.find((item) => item.id === e.target.value))) {
                setOpenRouterProvider("");
              }
            }}
            className="rounded border border-hairline bg-surface2 px-2 py-1 text-sm text-ink"
          >
            {providers.map((p) => (
              <option key={p.id} value={p.id}>
                {p.id}
              </option>
            ))}
          </select>
        </label>
        <label className="flex flex-col gap-1 text-xs text-ink-secondary">
          Model
          <input
            aria-label="model"
            data-testid="duckling-model"
            placeholder="anthropic/claude-sonnet-4.5"
            value={model}
            onChange={(e) => setModel(e.target.value)}
            className="rounded border border-hairline bg-surface2 px-2 py-1 text-sm text-ink"
          />
        </label>
      </div>

      <div className="grid gap-2 sm:grid-cols-2">
        <label className="flex flex-col gap-1 text-xs text-ink-secondary">
          Max output tokens per reply
          <input data-testid="duckling-max-tokens" value={maxTokens} inputMode="numeric"
            aria-invalid={invalidReply} placeholder="Automatic" onChange={e => setMaxTokens(e.target.value)}
            className="rounded border border-hairline bg-surface2 px-2 py-1 text-sm text-ink" />
          {invalidReply && <span role="alert">Enter a positive whole number, such as 131,072.</span>}
        </label>
        <label className="flex flex-col gap-1 text-xs text-ink-secondary">
          Context window (tokens)
          <input data-testid="duckling-context" value={contextTokens} inputMode="numeric"
            aria-invalid={invalidContext} placeholder="Automatic" onChange={e => setContextTokens(e.target.value)}
            className="rounded border border-hairline bg-surface2 px-2 py-1 text-sm text-ink" />
          {invalidContext && <span role="alert">Enter a positive whole number, such as 262,144.</span>}
        </label>
      </div>

      <details className="rounded border border-hairline p-2" data-testid="duckling-advanced">
        <summary className="cursor-pointer text-sm text-ink">Advanced details</summary>
        <div className="mt-2 space-y-2">
        <label className="flex items-center gap-2 text-sm text-ink-secondary">
          Capacity tier
        <select
          aria-label="model tier"
          data-testid="duckling-tier"
          value={tier}
          onChange={(e) => setTier(e.target.value as "" | "small" | "large")}
          title="declared capacity class used by tier-sensitive harness behavior"
          className="rounded border border-hairline bg-surface2 px-2 py-1 text-sm"
        >
          <option value="">tier: legacy auto</option>
          <option value="small">tier: small</option>
          <option value="large">tier: large</option>
        </select>
        </label>

      {openRouter && (
        <div className="rounded border border-hairline bg-surface2 p-2 text-sm" data-testid="openrouter-endpoint-config">
          <label className="flex flex-col gap-1">
            <span>OpenRouter serving provider</span>
            {endpointFailure || (endpointsLoaded && modelEndpoints.length === 0) ? (
              <input
                aria-label="OpenRouter provider code"
                data-testid="duckling-openrouter-provider-input"
                value={openRouterProvider}
                onChange={(event) => setOpenRouterProvider(event.target.value)}
                placeholder="deepinfra/fp4"
                className="rounded border border-hairline bg-page px-2 py-1 font-mono"
              />
            ) : (
              <select
                aria-label="OpenRouter serving provider"
                data-testid="duckling-openrouter-provider"
                value={openRouterProvider}
                onChange={(event) => chooseEndpoint(event.target.value)}
                className="rounded border border-hairline bg-page px-2 py-1"
              >
                <option value="">OpenRouter automatic routing</option>
                {openRouterProvider && !modelEndpoints.some((item) => item.tag === openRouterProvider) && (
                  <option value={openRouterProvider}>{openRouterProvider}</option>
                )}
                {modelEndpoints.map((endpoint) => (
                  <option key={endpoint.tag} value={endpoint.tag}>
                    {endpoint.provider_name} — {endpoint.tag}{endpoint.quantization ? ` — ${endpoint.quantization}` : ""}
                  </option>
                ))}
              </select>
            )}
          </label>
          {endpointsLoading && <p className="mt-1 text-xs text-ink-muted">Loading endpoints…</p>}
          {endpointFailure && (
            <p className="mt-1 text-xs text-warning">OpenRouter did not return a catalog; enter its endpoint tag directly. {endpointFailure}</p>
          )}
          {!endpointFailure && endpointsLoaded && modelEndpoints.length === 0 && (
            <p className="mt-1 text-xs text-ink-muted">No endpoint choices were returned for this model; enter an OpenRouter endpoint tag directly.</p>
          )}
          {selectedEndpoint && (
            <dl className="mt-2 grid grid-cols-2 gap-x-4 gap-y-1 text-xs" data-testid="openrouter-endpoint-details">
              <dt>quantization</dt><dd>{selectedEndpoint.quantization || "not disclosed"}</dd>
              <dt>price</dt><dd>${selectedEndpoint.input_per_mtok}/Mtok in · ${selectedEndpoint.output_per_mtok}/Mtok out</dd>
              <dt>prompt training</dt><dd>{policyLabel(selectedEndpoint.prompt_training, "not disclosed by API")}</dd>
              <dt>data retention</dt><dd>{selectedEndpoint.data_retention === "zero" ? "zero retention" : selectedEndpoint.data_retention || (selectedEndpoint.zero_data_retention === true ? "zero retention" : selectedEndpoint.zero_data_retention === false ? "retention allowed" : "not disclosed by API")}</dd>
              <dt>moderation</dt><dd>{policyLabel(selectedEndpoint.moderated, "not disclosed by API", "required", "not required")}</dd>
            </dl>
          )}
        </div>
      )}

      <div className="flex flex-wrap items-center gap-3 text-sm text-ink-secondary">

        <label className="flex items-center gap-1">
          <input
            type="checkbox"
            checked={nativeTools}
            data-testid="duckling-native-tools"
            onChange={(e) => setNativeTools(e.target.checked)}
          />
          native tool calling
        </label>
        <label
          className="flex items-center gap-1"
          title="the model accepts images — a triager with this sees a bug's screenshots"
        >
          <input
            type="checkbox"
            checked={vision === true}
            data-testid="duckling-vision"
            onChange={(e) => setVision(e.target.checked)}
          />
          {vision === undefined ? "vision: detect from provider catalog" : "vision"}
        </label>
        <label className="flex items-center gap-1">
          fallback
          <select
            aria-label="fallback duckling"
            data-testid="duckling-fallback"
            value={fallback}
            onChange={(e) => setFallback(e.target.value)}
            title="choose a fixed stand-in, or let the engine rank the fleet with the configured role criteria at reseat time"
            className="rounded border border-hairline bg-surface2 px-2 py-1"
          >
            <option value="">none</option>
            <option value="auto">auto — use Flock criteria</option>
            {fleet
              .filter((d) => d.id !== (existing?.id ?? ""))
              .map((d) => (
                <option key={d.id} value={d.id}>
                  {d.id}
                </option>
              ))}
          </select>
        </label>
        <label className="flex items-center gap-1">
          $/Mtok in
          <input
            aria-label="cost in"
            data-testid="duckling-cost-in"
            value={costIn}
            onChange={(e) => setCostIn(e.target.value)}
            className="w-20 rounded border border-hairline bg-surface2 px-2 py-1"
          />
        </label>
        <label className="flex items-center gap-1">
          out
          <input
            aria-label="cost out"
            data-testid="duckling-cost-out"
            value={costOut}
            onChange={(e) => setCostOut(e.target.value)}
            className="w-20 rounded border border-hairline bg-surface2 px-2 py-1"
          />
        </label>
      </div>

      <div className="flex flex-wrap items-center gap-2 text-sm text-ink-secondary">
        <span>roles:</span>
        {ROLES.map((r) => (
          <label key={r} className="flex items-center gap-1">
            <input
              type="checkbox"
              checked={roles.includes(r)}
              data-testid={`duckling-role-${r}`}
              onChange={(e) =>
                setRoles((cur) => (e.target.checked ? [...cur, r] : cur.filter((x) => x !== r)))
              }
            />
            {r}
          </label>
        ))}
        <span className="text-xs text-ink-muted">empty means any role — the roster decides</span>
      </div>

      {/* How the model generates. max_tokens is the cap on one reply, and a
          reasoning model without one spends its whole output budget thinking
          and returns nothing — which reads as a transport fault rather than a
          setting. */}
      <div className="flex flex-wrap items-center gap-3 text-sm text-ink-secondary">

        <label className="flex items-center gap-1">
          temperature
          <input
            aria-label="temperature"
            data-testid="duckling-temperature"
            placeholder="endpoint default"
            value={temperature}
            onChange={(e) => setTemperature(e.target.value)}
            className="w-32 rounded border border-hairline bg-surface2 px-2 py-1"
          />
        </label>
        <label
          className="flex items-center gap-1"
          title="Ask the endpoint not to spend the output budget on hidden reasoning. Only ever a request: what makes it safe is that an inline think block is stripped afterwards."
        >
          <input
            type="checkbox"
            checked={disableThinking}
            data-testid="duckling-disable-thinking"
            onChange={(e) => setDisableThinking(e.target.checked)}
          />
          suppress thinking
        </label>
      </div>

      {/* Eight slots is what the palette has. Past that it stops clearing the
          colour-vision floor, so a ninth would only look distinct. */}
      <div className="flex flex-wrap items-center gap-2 text-sm text-ink-secondary">
        colour
        <button
          type="button"
          aria-label="colour from the fleet"
          data-testid="duckling-color-0"
          aria-pressed={color === 0}
          onClick={() => setColor(0)}
          className={
            "rounded border px-2 py-1 text-xs " +
            (color === 0 ? "border-accent" : "border-hairline")
          }
        >
          auto
        </button>
        {[1, 2, 3, 4, 5, 6, 7, 8].map((slot) => (
          <button
            key={slot}
            type="button"
            aria-label={`colour ${slot}`}
            data-testid={`duckling-color-${slot}`}
            aria-pressed={color === slot}
            onClick={() => setColor(slot)}
            className={
              "h-6 w-6 rounded-full border-2 " +
              (color === slot ? "border-ink" : "border-transparent")
            }
            style={{ backgroundColor: `var(--series-${slot})` }}
          />
        ))}
      </div>

        </div>
      </details>

      <div className="flex gap-2">
        <button
          type="button"
          onClick={save}
          disabled={!id.trim() || !model.trim() || !provider || invalidReply || invalidContext}
          data-testid="duckling-save"
          className="rounded border border-hairline px-2 py-1 text-sm disabled:opacity-40"
        >
          Save
        </button>
        <button
          type="button"
          onClick={onCancel}
          className="rounded border border-hairline px-2 py-1 text-sm"
        >
          Cancel
        </button>
      </div>
    </div>
  );
}
