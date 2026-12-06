import { render, screen, waitFor, fireEvent } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { EngineClient, Run } from "../api/client";
import { CoordinatorLauncher, CoordinatorPreview } from "./Coordinator";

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
