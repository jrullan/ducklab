import { useEffect, useState } from "react";
import type { EngineClient, Run } from "../api/client";
import { routeHref } from "../app/routes";

export function CoordinatorLauncher({ client, projectId }: { client: EngineClient; projectId: string }) {
  const [brief, setBrief] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function start() {
    setBusy(true);
    setError("");
    try {
      const run = await client.chatStart(projectId, { aboutKind: "coordinator", aboutId: "", duckling: "", message: brief.trim() });
      window.location.hash = routeHref({ name: "run", id: run.id });
    } catch (e) {
      setError(String(e));
    } finally {
      setBusy(false);
    }
  }
  return <details className="rounded-card border border-hairline p-3">
    <summary className="cursor-pointer text-sm">Delegate a browser prototype</summary>
    <label className="mt-3 block text-sm">Brief and preferences
      <textarea value={brief} onChange={e => setBrief(e.target.value)} rows={3} className="mt-1 block w-full rounded border border-hairline bg-surface2 p-2" />
    </label>
    <button type="button" disabled={busy || !brief.trim()} onClick={start} className="mt-2 rounded border border-hairline px-3 py-1 text-sm">Start coordinator</button>
    {error && <p role="alert">{error}</p>}
  </details>;
}

// An opaque origin keeps prototype scripts away from the desktop and its engine client.
const policy = `<!doctype html><meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; media-src data:; form-action 'none'; base-uri 'none'">`;

export function CoordinatorPreview({ client, run }: { client: EngineClient; run: Run }) {
  const [page, setPage] = useState("");
  const [error, setError] = useState("");
  useEffect(() => { setPage(""); setError(""); }, [run.id]);
  useEffect(() => {
    let live = true;
    let timer: ReturnType<typeof setTimeout>;
    async function load() {
      try {
        const result = await client.runPrototype(run.id);
        if (live) { setPage(result.html); setError(""); }
      } catch (e) { if (live) setError(String(e)); }
      if (live && (run.status === "running" || run.status === "queued")) timer = setTimeout(load, 4000);
    }
    void load();
    return () => { live = false; clearTimeout(timer); };
  }, [client, run.id, run.status, run.pending_since]);
  function download() {
    const url = URL.createObjectURL(new Blob([policy, page], { type: "text/html" }));
    const anchor = document.createElement("a");
    anchor.href = url;
    anchor.download = "prototype.html";
    anchor.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  }
  return <section className="space-y-2 p-3">
    <h3 className="text-sm font-medium">Verified prototype</h3>
    {page ? <iframe title="Verified prototype" sandbox="allow-scripts" referrerPolicy="no-referrer" srcDoc={policy + page} className="h-96 w-full rounded border border-hairline bg-white" /> : <p className="text-sm text-ink-muted">{run.status === "running" || run.status === "queued" ? "Waiting for a browser-verified version." : "No version has passed the browser checks yet."}</p>}
    {page && <button type="button" className="text-sm underline" onClick={download}>Download prototype</button>}
    {error && <p role="alert">{error}</p>}
  </section>;
}
