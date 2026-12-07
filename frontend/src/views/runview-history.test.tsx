import { describe, it, expect } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { RunView } from "./RunView";
import { useRuns } from "../store/runs";
import { EngineClient } from "../api/client";

// The store is fed by the live event stream, so a run that finished before
// this client connected had no conversation, no gate and no tool timeline —
// a blank lane beside a header saying the run passed. Clients hold no state
// (I11), so the record has to be fetched.
describe("RunView on a run it did not watch live", () => {
  it("fetches the run's history when opened", async () => {
    useRuns.setState({ runs: {}, events: {}, deltas: {}, acceptState: {}, needsResync: false, connection: "open" });

    const asked: string[] = [];
    const client = new EngineClient({
      baseUrl: "http://engine",
      token: "t",
      fetchFn: (async (url: string) => {
        const path = String(url).replace("http://engine", "");
        asked.push(path);
        if (path === "/v1/runs/r-past") {
          return new Response(
            JSON.stringify({
              run: {
                id: "r-past", project_id: "p", stage: "build", mode: "pair",
                task_id: "T-001", status: "done", verdict: "PASSED",
                started_at: "2026-07-26T00:00:00Z",
              },
              events: [
                { seq: 1, type: "turn_start", run_id: "r-past", data: { duckling: "pato-uno", role: "implementer", turn: 0 } },
                { seq: 2, type: "message", run_id: "r-past", data: { role: "implementer", content: "Fixed add.go." } },
                { seq: 3, type: "turn_end", run_id: "r-past", data: { role: "implementer", turn: 0 } },
              ],
            }),
            { status: 200, headers: { "Content-Type": "application/json" } },
          );
        }
        return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
      }) as unknown as typeof fetch,
    });

    render(<RunView runId="r-past" client={client} />);

    await waitFor(() => expect(asked).toContain("/v1/runs/r-past"));
    await waitFor(() => expect(useRuns.getState().events["r-past"]?.length).toBe(3));
  });
});

it("resumes a previously aborted coordinator directly from its prototype", async () => {
  useRuns.setState({ runs: {}, events: {}, deltas: {}, acceptState: {}, needsResync: false, connection: "open" });
  const id = "stopped-game";
  const record = { id, project_id: "game", task_id: "", stage: "chat", roster: { coordinator: "lead" }, mode: "solo", started_at: "2026-12-07T00:00:00Z" };
  let resumes = 0;
  const client = new EngineClient({
    baseUrl: "http://engine", token: "t",
    fetchFn: async (url, init) => {
      const path = new URL(String(url)).pathname;
      const active = { ...record, status: "running", verdict: "", next: ["abort"] };
      if (path === `/v1/runs/${id}/resume` && init?.method === "POST") {
        resumes++;
        return Response.json(active);
      }
      if (path === `/v1/runs/${id}`) return Response.json({
        run: resumes ? active : { ...record, status: "failed", verdict: "ABORTED", next: ["resume"] }, events: [],
      });
      if (path.endsWith("/prototype")) return Response.json({ html: "<p>Saved game</p>", checks: [] });
      return Response.json({});
    },
  });
  render(<RunView runId={id} client={client} />);
  expect(await screen.findByTitle("Verified prototype")).toBeTruthy();
  fireEvent.click(await screen.findByRole("button", { name: "Resume coordinator" }));
  await waitFor(() => expect(useRuns.getState().runs[id]?.status).toBe("running"));
  expect(resumes).toBe(1);
  expect(screen.queryByRole("button", { name: "Resume coordinator" })).toBeNull();
});
