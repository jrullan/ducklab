import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { useRuns } from "../store/runs";
import type { EngineClient, Run } from "../api/client";
import { CoordinatorLauncher, CoordinatorPreview, coordinatorStatus, projectCoordinator } from "./Coordinator";

it("starts project-scoped delegation and opens the session", async () => {
  const chatStart = vi.fn().mockResolvedValue({ id: "r-game" });
  render(<CoordinatorLauncher client={{ chatStart } as unknown as EngineClient} projectId="game" />);
  fireEvent.change(screen.getByRole("textbox"), { target: { value: " Build a game " } });
  fireEvent.click(screen.getByText("Start coordinator"));
  await waitFor(() => expect(location.hash).toBe("#/runs/r-game"));
  expect(chatStart).toHaveBeenCalledWith("game", { aboutKind: "coordinator", aboutId: "", duckling: "", message: "Build a game" });
});

it("opens the delivered artifact in an opaque sandbox", async () => {
  const client = { runPrototype: vi.fn().mockResolvedValue({ html: "<html>Playable</html>", checks: [] }) };
  render(<CoordinatorPreview client={client as unknown as EngineClient} run={{ id: "r-game", status: "paused" } as Run} />);
  const frame = await screen.findByTitle("Verified prototype");
  expect(frame.getAttribute("sandbox")).toBe("allow-scripts");
  expect(frame.getAttribute("srcdoc")).toContain("<html>Playable</html>");
  expect(screen.getByText("Download prototype")).toBeTruthy();
});

it("opens the selected project's working coordinator and follows feedback through delegation", () => {
  const run: Run = { mode: "solo", task_id: "", verdict: "", started_at: "2026-12-07T00:00:00Z", id: "dd", project_id: "game", stage: "chat", status: "paused", pending_kind: "chat", roster: { coordinator: "sol" } };
  const other = { ...run, id: "other", project_id: "other" };
  const store = useRuns.getState();
  store.setRuns([other, run]);
  expect(projectCoordinator(useRuns.getState().runs, "game")?.id).toBe("dd");
  expect(coordinatorStatus(run)).toBe("Waiting for your feedback");
  store.applyEvent({run_id: "dd", type: "message", data: {role: "human", content: "continue"}});
  const status = () => coordinatorStatus(useRuns.getState().runs.dd!, useRuns.getState().events.dd);
  expect(status()).toBe("Checking the flock");
  store.applyEvent({run_id: "dd", type: "turn_start", data: {role: "coordinator", duckling: "sol"}});
  expect(status()).toBe("sol is thinking");
  store.applyEvent({run_id: "dd", type: "turn_start", data: {role: "implementer", duckling: "backup"}});
  expect(status()).toBe("backup is implementing");
  store.applyEvent({run_id: "dd", type: "human_needed", data: {kind: "chat"}});
  expect(status()).toBe("Waiting for your feedback");
  store.applyEvent({run_id: "dd", type: "run_end", data: {verdict: "ABORTED"}});
  expect(status()).toBe("Stopped");
  expect(useRuns.getState().runs.dd?.next).toEqual(["resume"]);
  store.applyEvent({run_id: "dd", type: "checkpoint", data: {reason: "resume"}});
  expect(status()).toBe("Checking the flock");
  expect(useRuns.getState().runs.dd?.verdict).toBe("");
});
