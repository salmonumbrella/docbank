import { afterEach, expect, it, vi } from "vite-plus/test";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/svelte";
import { APIError, NetworkError } from "./api-transport.js";
import MemoryHolds from "./MemoryHolds.svelte";
import { fixture } from "./memory-test-fixtures.js";
import type { Hold } from "./memoryClient.js";

const button = (name: string) => screen.findByRole("button", { name });
const click = async (name: string) => fireEvent.click(await button(name));
const input = async (value: string) =>
  fireEvent.input(await screen.findByLabelText("Reason"), { target: { value } });

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it("reuses the original key when edits restore the trimmed reason after a lost reply", async () => {
  const { holdsProps, held, client } = fixture();
  client.holds
    .mockResolvedValueOnce({ matches: [], otherProtection: false })
    .mockResolvedValue({ matches: [held], otherProtection: false });
  client.hold.mockRejectedValueOnce(new NetworkError("offline")).mockResolvedValue(held);
  render(MemoryHolds, holdsProps);
  await input("  Restore drill  ");
  await click("Place hold");
  await button("Retry hold");
  expect(screen.queryByText("No active holds")).toBeNull();
  expect(screen.getByText("Retention unknown")).toBeTruthy();
  await input("Restore drillx");
  await button("Place hold");
  await input(" Restore drill");
  expect(screen.getByText("Retention unknown")).toBeTruthy();
  await click("Retry hold");
  await screen.findByText("Held");
  expect(client.hold).toHaveBeenCalledTimes(2);
  expect(client.hold.mock.calls[0]!.slice(0, 3)).toEqual([
    holdsProps.receipt,
    "Restore drill",
    expect.stringMatching(/^[a-f0-9-]{36}$/),
  ]);
  expect(client.hold.mock.calls[1]!.slice(0, 3)).toEqual(client.hold.mock.calls[0]!.slice(0, 3));
  expect(client.holds).toHaveBeenCalledTimes(2);
});

it("changes keys when the reason changes and prevents concurrent submission", async () => {
  const { holdsProps, client, held } = fixture();
  let finish!: (hold: Hold) => void;
  client.hold.mockRejectedValueOnce(new NetworkError("offline")).mockReturnValueOnce(
    new Promise((resolve) => {
      finish = resolve;
    }),
  );
  render(MemoryHolds, holdsProps);
  await input("one");
  await click("Place hold");
  await button("Retry hold");
  await input("two");
  const place = await button("Place hold");
  await fireEvent.click(place);
  await fireEvent.click(place);
  expect(client.hold).toHaveBeenCalledTimes(2);
  expect(client.hold.mock.calls[1]![1]).toBe("two");
  expect(client.hold.mock.calls[0]![2]).not.toBe(client.hold.mock.calls[1]![2]);
  await act(async () => finish(held));
});

it("rejects controls, slashes, whitespace and overlong UTF-8 before creating", async () => {
  const { holdsProps, client } = fixture();
  render(MemoryHolds, holdsProps);
  for (const reason of ["  ", "hi\tthere", "bad\u0081", "a/b", "a\\b", "😀".repeat(64) + "!"]) {
    await input(reason);
    expect(((await button("Place hold")) as HTMLButtonElement).disabled).toBe(true);
  }
  expect(client.hold).not.toHaveBeenCalled();
  await input("😀".repeat(64));
  expect(((await button("Place hold")) as HTMLButtonElement).disabled).toBe(false);
});

it("refreshes the holds after a definitive conflict on retry", async () => {
  const { holdsProps, client, held } = fixture();
  client.holds
    .mockResolvedValueOnce({ matches: [], otherProtection: false })
    .mockResolvedValue({ matches: [held], otherProtection: false });
  client.hold
    .mockRejectedValueOnce(new NetworkError("offline"))
    .mockRejectedValueOnce(new APIError("private", 409, "memory_hold_conflict"));
  render(MemoryHolds, holdsProps);
  await input("Restore drill");
  await click("Place hold");
  await click("Retry hold");
  await screen.findByText(/conflicts with an existing hold/i);
  await screen.findByText("Held");
  expect(screen.getByText(held.id)).toBeTruthy();
  await button("Place hold");
});

it("explains the writer checkpoint requirement and drops stale holds if refresh fails", async () => {
  const { holdsProps, client, held } = fixture();
  client.holds
    .mockResolvedValueOnce({ matches: [held], otherProtection: false })
    .mockRejectedValueOnce(new NetworkError("offline"));
  client.hold.mockRejectedValue(new APIError("private", 409, "memory_receipt_unavailable"));
  render(MemoryHolds, holdsProps);
  await screen.findByText("Held");
  await input("Restore drill");
  await click("Place hold");
  await screen.findByText(/writer checkpoint/i);
  await screen.findByText("Retention unknown");
  expect(document.body.textContent).not.toContain("private");
  expect(screen.queryByText("Held")).toBeNull();
  expect(screen.queryByText(held.id)).toBeNull();
});

it("never treats an already released replay as active", async () => {
  const { holdsProps, client, held } = fixture();
  client.hold.mockResolvedValue({ ...held, released: true });
  render(MemoryHolds, holdsProps);
  await input("Restore drill");
  await click("Place hold");
  await screen.findByText(/already released/i);
  expect(screen.queryByText("Held")).toBeNull();
  expect(client.holds).toHaveBeenCalledTimes(2);
});

it("distinguishes protection on another observation and a failed listing", async () => {
  const { holdsProps, client } = fixture();
  client.holds
    .mockRejectedValueOnce(new NetworkError("private"))
    .mockResolvedValue({ matches: [], otherProtection: true });
  render(MemoryHolds, holdsProps);
  await screen.findByText("Retention unknown");
  expect(screen.queryByText("No active holds")).toBeNull();
  await click("Retry");
  await screen.findByText(/another observation/i);
  expect(screen.queryByRole("button", { name: /Release/ })).toBeNull();
  expect(screen.queryByText("No active holds")).toBeNull();
});

it("confirms the intended ID and reason, restores focus on Cancel and reloads the remaining hold", async () => {
  const { holdsProps, client, held } = fixture();
  const other = { ...held, id: "55555555-5555-4555-8555-555555555555", reason: "Other" };
  client.holds
    .mockResolvedValueOnce({ matches: [held, other], otherProtection: false })
    .mockResolvedValue({ matches: [other], otherProtection: false });
  render(MemoryHolds, holdsProps);
  await screen.findByText("Held");
  const trigger = screen.getAllByRole("button", { name: /Release hold/ })[0]!;
  await fireEvent.click(trigger);
  const confirm = await screen.findByRole("group", { name: "Confirm release" });
  expect(confirm.textContent).toContain(held.id);
  expect(confirm.textContent).toContain(held.reason);
  await click("Cancel");
  expect(document.activeElement).toBe(trigger);
  expect(client.release).not.toHaveBeenCalled();
  await fireEvent.click(trigger);
  await click("Confirm release");
  await waitFor(() => expect(screen.queryByText(held.reason)).toBeNull());
  expect(client.release).toHaveBeenCalledWith(holdsProps.receipt, held.id, expect.any(AbortSignal));
  expect(screen.getByText(other.reason)).toBeTruthy();
  expect(screen.getByText(other.owner)).toBeTruthy();
  expect(screen.getByText(other.id)).toBeTruthy();
});

it.each([401, 403, 404])("clears held details on a denied release (%s)", async (status) => {
  const { holdsProps, client, held, onauthfailure } = fixture();
  client.holds.mockResolvedValue({ matches: [held], otherProtection: false });
  client.release.mockRejectedValue(new APIError("private", status, "memory_unavailable"));
  render(MemoryHolds, holdsProps);
  await fireEvent.click(await screen.findByRole("button", { name: /Release hold/ }));
  await click("Confirm release");
  await screen.findByText("Retention unknown");
  expect(document.body.textContent).not.toContain(held.reason);
  expect(document.body.textContent).not.toContain("private");
  expect(onauthfailure).toHaveBeenCalledTimes(status === 401 ? 1 : 0);
});

it("ignores a late acknowledgement after changing observations", async () => {
  const { holdsProps, client, b, held } = fixture();
  let finish!: (hold: Hold) => void;
  client.hold.mockReturnValueOnce(
    new Promise((resolve) => {
      finish = resolve;
    }),
  );
  const view = render(MemoryHolds, holdsProps);
  await input("restore-drill");
  await click("Place hold");
  await view.rerender({ ...holdsProps, receipt: b.receipt });
  await act(async () => finish(held));
  expect(client.hold.mock.calls[0]![3].aborted).toBe(true);
  expect(client.holds).toHaveBeenCalledTimes(2);
  expect(client.release).not.toHaveBeenCalled();
  expect((screen.getByLabelText("Reason") as HTMLInputElement).value).toBe("");
  expect(screen.queryByText(held.reason)).toBeNull();
});
