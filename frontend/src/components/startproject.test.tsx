import { describe, it, expect, vi } from "vitest";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { StartProject, isAbsolutePath, slugPreview } from "./StartProject";
import { ApiError, type EngineClient } from "../api/client";

const started = { project: { id: "ti-36x", name: "TI-36X", path: "/home/x/Ducklab/ti-36x" }, run_id: "r-1" };

// B-456: from an idea to a drafting run in one form.
describe("StartProject", () => {
  it("needs only a name, defaults the folder, and sends the brief and references", async () => {
    const projectStart = vi.fn(() => Promise.resolve(started));
    const onStarted = vi.fn();
    render(<StartProject client={{ projectStart } as unknown as EngineClient} onStarted={onStarted} />);
    expect(screen.getByTestId("start-submit")).toBeDisabled();
    fireEvent.change(screen.getByTestId("start-brief"), { target: { value: "A pixel perfect TI-36X Pro." } });
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "TI-36X" } });
    expect(screen.getByTestId("start-path")).toHaveAttribute("placeholder", "~/Ducklab/ti-36x");
    fireEvent.change(screen.getByTestId("start-refs"), { target: { value: "/pics/front.png\n/notes/brief.md" } });
    expect(screen.getByTestId("start-project")).toHaveTextContent("1 image: shown to a model that can see");
    fireEvent.click(screen.getByTestId("start-submit"));
    await waitFor(() => expect(onStarted).toHaveBeenCalledWith(started));
    expect(projectStart).toHaveBeenCalledWith({
      name: "TI-36X", brief: "A pixel perfect TI-36X Pro.", refs: ["/pics/front.png", "/notes/brief.md"],
    });
  });

  it("assigns a project coordinator while creating the first project", async () => {
    const projectStart = vi.fn().mockResolvedValue(started);
    const ducklings = vi.fn().mockResolvedValue([{ id: "lead" }]);
    render(<StartProject client={{ projectStart, ducklings } as unknown as EngineClient} onStarted={vi.fn()} />);
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "Game" } });
    fireEvent.change(screen.getByTestId("start-brief"), { target: { value: "Build a game" } });
    fireEvent.click(screen.getByLabelText("Delegate a browser prototype to the coordinator"));
    await screen.findByRole("option", { name: "lead" });
    fireEvent.change(screen.getByLabelText("Project coordinator"), { target: { value: "lead" } });
    fireEvent.click(screen.getByTestId("start-submit"));
    await waitFor(() => expect(projectStart).toHaveBeenCalledWith({
      name: "Game", brief: "Build a game", coordinate: true, coordinator: "lead",
    }));
  });

  // B-520: a guidebook the person marks as scope is sent with its role;
  // the rest stay plain (background) paths.
  it("sends a reference marked scope with its role", async () => {
    const projectStart = vi.fn(() => Promise.resolve(started));
    render(<StartProject client={{ projectStart } as unknown as EngineClient} onStarted={vi.fn()} />);
    fireEvent.change(screen.getByTestId("start-brief"), { target: { value: "Match the manual." } });
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "TI-36X" } });
    fireEvent.change(screen.getByTestId("start-refs"), { target: { value: "/m/guide.md\n/m/notes.md" } });
    expect(screen.getByTestId("start-refs-scope-hint")).toBeInTheDocument();
    fireEvent.click(screen.getAllByTestId("start-refs-scope")[0]!);
    fireEvent.click(screen.getByTestId("start-submit"));
    await waitFor(() => expect(projectStart).toHaveBeenCalled());
    expect(projectStart).toHaveBeenCalledWith({
      name: "TI-36X", brief: "Match the manual.", refs: [{ path: "/m/guide.md", role: "scope" }, "/m/notes.md"],
    });
  });

  // B-463: asked once, in plain words, and sent with the retry.
  it("asks for a git identity when the machine has none, then retries with it", async () => {
    const projectStart = vi.fn()
      .mockRejectedValueOnce(new ApiError("git needs a name and email", 400, "git_identity_required"))
      .mockResolvedValueOnce(started);
    const onStarted = vi.fn();
    render(<StartProject client={{ projectStart } as unknown as EngineClient} onStarted={onStarted} />);
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "TI-36X" } });
    fireEvent.click(screen.getByTestId("start-submit"));
    expect(await screen.findByTestId("start-git-identity")).toHaveTextContent("saved for this project only");
    expect(screen.queryByTestId("start-failure")).toBeNull();
    expect(screen.getByTestId("start-submit")).toBeDisabled();
    fireEvent.change(screen.getByTestId("start-git-name"), { target: { value: "Ada" } });
    fireEvent.change(screen.getByTestId("start-git-email"), { target: { value: "ada@example.com" } });
    fireEvent.click(screen.getByTestId("start-submit"));
    await waitFor(() => expect(onStarted).toHaveBeenCalled());
    expect(projectStart).toHaveBeenLastCalledWith(expect.objectContaining({ git_name: "Ada", git_email: "ada@example.com" }));
  });

  it("refuses a relative or ~ folder before sending, with the fix", () => {
    render(<StartProject client={{ projectStart: vi.fn() } as unknown as EngineClient} onStarted={vi.fn()} />);
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "calc" } });
    fireEvent.change(screen.getByTestId("start-path"), { target: { value: "~/code/calc" } });
    expect(screen.getByTestId("start-path-problem")).toHaveTextContent("full folder path");
    expect(screen.getByTestId("start-submit")).toBeDisabled();
  });

  it("accepts absolute folders on every platform the desktop runs on", () => {
    for (const p of ["/home/ada/calc", "C:\\Users\\ada\\calc", "D:/work/calc", "\\\\server\\share\\calc"]) {
      expect(isAbsolutePath(p)).toBe(true);
    }
    for (const p of ["~/calc", "calc", "./calc", "C:calc"]) {
      expect(isAbsolutePath(p)).toBe(false);
    }
  });

  it("previews the folder slug the engine will use", () => {
    expect(slugPreview("TI-36X Pro")).toBe("ti-36x-pro");
  });
});

// B-459: a kind of project is chosen up front, so the result is previewable.
describe("StartProject presets", () => {
  it("offers the engine's presets, defaults to none, and sends the choice", async () => {
    const projectStart = vi.fn(() => Promise.resolve(started));
    const projectPresets = vi.fn(() => Promise.resolve([
      { id: "web-page", label: "A web page that runs locally (one file)", summary: "One self-contained index.html." },
    ]));
    render(<StartProject client={{ projectStart, projectPresets } as unknown as EngineClient} onStarted={vi.fn()} />);
    expect(await screen.findByTestId("start-presets")).toHaveTextContent("A web page that runs locally");
    expect(screen.getByTestId("start-preset-none")).toBeChecked();
    fireEvent.click(screen.getByTestId("start-preset-web-page"));
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "calc" } });
    fireEvent.click(screen.getByTestId("start-submit"));
    await waitFor(() => expect(projectStart).toHaveBeenCalledWith(expect.objectContaining({ preset: "web-page" })));
  });
});

// The default folder is the person's preference.
describe("StartProject folder preference", () => {
  it("previews the new project under the preferred folder", async () => {
    const projectDefaults = vi.fn(() => Promise.resolve({ projects_dir: "/srv/work", effective: "/srv/work" }));
    render(<StartProject client={{ projectStart: vi.fn(), projectDefaults } as unknown as EngineClient} onStarted={vi.fn()} />);
    fireEvent.change(screen.getByTestId("start-name"), { target: { value: "Calc" } });
    await waitFor(() => expect(screen.getByTestId("start-path")).toHaveAttribute("placeholder", "/srv/work/calc"));
  });
});
