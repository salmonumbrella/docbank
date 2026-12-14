import { afterEach, expect, it } from "vite-plus/test";
import { cleanup, render, screen } from "@testing-library/svelte";
import MemoryOKF from "./MemoryOKF.svelte";
import { staleConcept } from "./memory-test-fixtures.js";
import type { Reading } from "./memoryClient.js";

afterEach(cleanup);

// Simulate wire values outside the generated client's enum and array types.
function response(fields: Record<string, unknown>) {
  return { okf: { ...staleConcept, ...fields } as Reading["okf"] };
}

function expectWarning(label: string) {
  expect(screen.getByText(label).closest(".kit-chip--tone-warning")).toBeTruthy();
}

it("warns on expired and recognizes only stale as the server's stale expiry", async () => {
  const view = render(MemoryOKF, response({ expiry: "expired" }));
  expectWarning("Expiry unknown");
  expect(screen.queryByText(/^(Stale|Fresh|expired)$/)).toBeNull();
  await view.rerender({ okf: staleConcept });
  expectWarning("Stale");
  expect(screen.queryByText("Expiry unknown")).toBeNull();
});

it.each(["unknown", "constructor", "__proto__", "toString", ""])(
  "warns for unassessed or unmapped enum values (%s)",
  (value) => {
    render(
      MemoryOKF,
      response({
        status: value,
        expiry: value,
        recorded_tier: value,
        profile_state: value,
      }),
    );
    expectWarning("Status unknown");
    expectWarning("Expiry unknown");
    expectWarning("Review unknown");
    expectWarning("Profile unknown");
  },
);

it("does not echo an unknown kind or treat it as a concept", () => {
  render(MemoryOKF, response({ kind: "future-kind" }));
  expectWarning("OKF kind unknown");
  expect(screen.queryByText(/future-kind|Draft|Stale|Recorded/)).toBeNull();
});

it("ignores null and non-array findings while keeping valid labels and findings", async () => {
  const view = render(MemoryOKF, response({ findings: null }));
  expectWarning("Stale");
  expect(screen.getByText("Draft")).toBeTruthy();
  expect(screen.getByText("Recorded human review · applicability unknown")).toBeTruthy();
  await view.rerender(response({ findings: "profile.missing_title" }));
  expect(screen.queryByText("profile.missing_title")).toBeNull();
  await view.rerender(response({ findings: ["profile.missing_title", "base.invalid_expiry"] }));
  expect(screen.getByText("profile.missing_title, base.invalid_expiry")).toBeTruthy();
});
