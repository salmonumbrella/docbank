import { vi } from "vite-plus/test";
import { exact, type MemoryClient, type Reading, type Hold, type Page } from "./memoryClient.js";
import type { Selection, Target } from "./memoryRoute.js";

export const staleConcept = {
  kind: "concept",
  profile_state: "fail",
  status: "draft",
  expiry: "stale",
  recorded_tier: "human-reviewed",
  review_applicability: "unknown",
  findings: ["profile.missing_title"],
} satisfies NonNullable<Reading["okf"]>;

export function fixture() {
  const ops = { v: "west", c: "ops" };
  const lab = { v: "west", c: "lab" };
  const a: Reading = {
    receipt: {
      vault_id: ops.v,
      collection_id: ops.c,
      lineage_id: "one",
      path: "restore.md",
      node_id: 42,
      content_version_id: "11111111-1111-4111-8111-111111111111",
      observed_at: "2026-12-08T12:00:00.123456789Z",
      sha256: "df7f121f01141514905c7b12c0e4d6a5721c093dda655a34020152fc771a43cf",
      size: 9,
    },
    text: "Restore A",
    complete: true,
    outline: [],
    is_current: false,
    indexing: { lexical: "ready" },
  };
  const b: Reading = {
    ...a,
    receipt: {
      ...a.receipt,
      content_version_id: "22222222-2222-4222-8222-222222222222",
      observed_at: "2026-12-14T12:00:00.987654321Z",
      sha256: "d3640aba82aa785565357d80dca00096eec18783fce30780a806a31c73a97983",
    },
    text: "Restore B",
    is_current: true,
  };
  const opsPage: Page = {
    rows: [{ ...b.receipt, readiness: "ready" }],
    total: 1,
    complete_as_of: "2026-12-14T12:05:00Z",
    capture_mode: "prompt",
  };
  const labPage: Page = {
    ...opsPage,
    rows: [
      {
        ...opsPage.rows[0]!,
        collection_id: lab.c,
        lineage_id: "two",
        path: "sample.md",
        node_id: 43,
        content_version_id: "33333333-3333-4333-8333-333333333333",
        sha256: "95a2f1edb08a76120b82cec7c93ca477618639f04beac7d2aeba2dc039d43715",
        size: 6,
      },
    ],
  };
  const held: Hold = {
    id: "44444444-4444-4444-8444-444444444444",
    owner: "vault-operator",
    reason: "restore-drill",
  };
  const client = {
    collections: vi.fn<MemoryClient["collections"]>().mockResolvedValue([ops, lab]),
    page: vi.fn<MemoryClient["page"]>(async (scope) => (scope.c === ops.c ? opsPage : labPage)),
    history: vi.fn<MemoryClient["history"]>().mockResolvedValue({ rows: [] }),
    read: vi.fn<MemoryClient["read"]>(async (target) =>
      target.kind === "exact" && target.id === a.receipt.content_version_id ? a : b,
    ),
    identify: vi.fn<MemoryClient["identify"]>(async (_scope, _node, id) =>
      exact(id === b.receipt.content_version_id ? b.receipt : a.receipt),
    ),
    holds: vi
      .fn<MemoryClient["holds"]>()
      .mockResolvedValue({ matches: [], otherProtection: false }),
    hold: vi.fn<MemoryClient["hold"]>().mockResolvedValue(held),
    release: vi.fn<MemoryClient["release"]>().mockResolvedValue(undefined),
  } satisfies MemoryClient;
  const navigate = vi.fn<(selection: Selection) => void>();
  const onauthfailure = vi.fn<(cause: unknown) => void>();
  const props = {
    client,
    navigate,
    onauthfailure,
    selection: { kind: "list", ...ops } as Selection | "invalid",
  };
  const reader = { ...props, selection: exact(a.receipt) as Target };
  const holdsProps = { client, receipt: a.receipt, onauthfailure };
  return {
    client,
    props,
    ops,
    lab,
    opsPage,
    labPage,
    a,
    b,
    reader,
    held,
    holdsProps,
    navigate,
    onauthfailure,
  };
}
