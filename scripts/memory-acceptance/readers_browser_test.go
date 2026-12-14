//go:build memory_acceptance

package acceptance

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

var (
	readerNode     = flag.String("reader-node-bin", "", "absolute path to the approved Node executable")
	readerChromium = flag.String("reader-chromium-bin", "", "absolute path to the approved Chromium executable")
)

// The launch fragment travels only on stdin. Neither Playwright diagnostics
// nor a failed assertion may print tokens, host paths or original Markdown.
func (r *rig) readerBrowser(ctx context.Context, script string, input any) {
	r.t.Helper()
	for _, bin := range []string{*readerNode, *readerChromium} {
		info, err := os.Stat(bin)
		if !filepath.IsAbs(bin) || err != nil || !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
			r.t.Fatal("supply absolute executable -reader-node-bin and -reader-chromium-bin")
		}
	}
	pkg, err := filepath.Abs("../../frontend/package.json")
	check(r.t, err)
	if _, err := os.Stat(filepath.Join(filepath.Dir(pkg), "node_modules/@playwright/test/package.json")); err != nil {
		r.t.Fatal("fixture requires frontend Playwright dependencies")
	}
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	// Never let a missing embedded app trigger an automatic replacement.
	launch, err := r.readerConnection(ctx).WebSessionURL(ctx)
	if err != nil {
		r.t.Fatal("fixture daemon could not issue a browser session")
	}
	args, err := json.Marshal(readerArgs{"launch": launch, "pkg": pkg, "chromium": *readerChromium, "input": input})
	check(r.t, err)
	cmd := exec.CommandContext(ctx, *readerNode, "--input-type=module", "-e", readerBrowserStart+script+readerBrowserEnd)
	isolateCommand(cmd)
	cmd.WaitDelay = 3 * time.Second
	cmd.Env = append(r.env(), "DOCBANK_TELEMETRY_ENABLED=0")
	cmd.Dir = r.path("workspace")
	cmd.Stdin = bytes.NewReader(args)
	output, err := cmd.Output()
	if err != nil || string(output) != "pass" {
		// Only report fixed checkpoints. Never forward arbitrary child output.
		switch stage := string(output); stage {
		case "session", "chromium", "context", "navigation", "workspace", "inventory",
			"list label", "open note", "reader path", "reader identity", "reader label", "back", "exact version", "copy reference",
			"comparison", "revocation", "clear reader", "cleanup":
			r.t.Fatalf("isolated Memory browser check failed at %s", stage)
		}
		r.t.Fatal("isolated Memory browser check failed")
	}
}

const readerBrowserStart = `
import {createRequire} from "node:module";
import {readFileSync} from "node:fs";
let stage="session";
try {
const args = JSON.parse(readFileSync(0,"utf8"));
const {chromium,expect:baseExpect} = createRequire(args.pkg)("@playwright/test");
const expect=baseExpect.configure({timeout:15000});
const input=args.input, launch=new URL(args.launch);
if (launch.protocol!=="http:" || !/^docbank-[0-9a-f]{32}\.docbank\.localhost$/.test(launch.hostname) ||
    !new URLSearchParams(launch.hash.slice(1)).get("web_session")) throw Error();
stage="chromium";
const browser=await chromium.launch({executablePath:args.chromium,headless:true,timeout:30000,
  args:["--disable-background-networking","--no-proxy-server","--host-resolver-rules=MAP *.docbank.localhost 127.0.0.1, MAP * ~NOTFOUND"]});
const stop=setTimeout(()=>browser.close(),100000);
try {
  stage="context";
  const context=await browser.newContext({permissions:[],serviceWorkers:"block",viewport:{width:1440,height:960}});
  await context.route("**/*",route=>new URL(route.request().url()).origin===launch.origin ? route.continue() : route.abort());
  const page=await context.newPage();
  page.setDefaultTimeout(20000);
  await page.addInitScript(({origin,credentials})=>{
    if(window.top!==window || location.origin!==origin) return;
    // Force the manual reference fallback without touching the host clipboard.
    Object.defineProperty(navigator,"clipboard",{value:undefined});
    Object.defineProperty(document,"execCommand",{value:()=>false});
    const hash=new URLSearchParams(location.hash.slice(1));
    new URLSearchParams(credentials).forEach((v,k)=>hash.set(k,v));
    history.replaceState(null,"","#"+hash);
  },{origin:launch.origin,credentials:launch.hash.slice(1)});
  await context.grantPermissions([],{origin:launch.origin});
  stage="navigation";
  await page.goto(launch.origin);
  stage="workspace";
`
const readerBrowserEnd = `
  stage="cleanup";
  await context.close();
} finally {
  clearTimeout(stop);
  await browser.close();
}
process.stdout.write("pass");
} catch {
  process.stdout.write(stage);
  process.exitCode=1;
}
`

func (r *rig) readerComparison(ctx context.Context, p result) {
	r.t.Helper()
	r.readerCompareLines(ctx, p, "# A", "# B")
}

// The handoff replaces one line. The type-only OKF fixture just appends one.
func (r *rig) readerCompareLines(ctx context.Context, p result, removed, added string) {
	r.t.Helper()
	r.readerBrowser(ctx, `
const {a,b,removed,added}=input;
const button=name=>page.getByRole("button",{name,exact:true});
const ref=new URL("/memory",launch);
ref.hash=new URLSearchParams({kind:"exact",v:a.vault_id,c:a.collection_id,l:a.lineage_id,
  n:String(a.node_id),id:a.content_version_id,at:a.observed_at});
stage="exact version";
await page.goto(ref.href);
await expect(page.getByText(a.sha256,{exact:true})).toBeVisible();
await expect(page.getByText("Held",{exact:true})).toBeVisible();
stage="copy reference";
expect(await page.evaluate(()=>navigator.clipboard===undefined && Object.hasOwn(document,"execCommand"))).toBe(true);
await button("Copy reference").click();
const reference=page.getByLabel("Exact reference",{exact:true});
await expect(reference).toBeVisible();
const [url,receipt,...extra]=(await reference.inputValue()).split("\n");
expect(extra).toHaveLength(0);
expect(url).toBe(ref.href);
expect(JSON.parse(receipt)).toEqual(a);
stage="comparison";
await button("Compare with current").click();
const diff=page.getByRole("region",{name:"Differences"});
for(const value of [a.content_version_id,b.content_version_id])
  await expect(diff.getByText(value,{exact:true})).toBeVisible();
const lines=diff.getByRole("list",{name:"Changed lines"}).getByRole("listitem");
await expect(lines).toHaveCount(removed ? 2 : 1);
for(const [kind,line] of [["Removed",removed],["Added",added]]) {
  if(!line) continue;
  const row=lines.filter({has:page.getByText(kind,{exact:true})});
  await expect(row.getByText(kind,{exact:true})).toBeVisible();
  await expect(row.getByText(line,{exact:true})).toBeVisible();
}
stage="revocation";
const session=new URLSearchParams(launch.hash.slice(1)).get("web_session");
const statuses=await page.evaluate(async ({session,a})=>{
  const headers={"X-Docbank-Web-Session":session,"Content-Type":"application/json"};
  const body=JSON.stringify({collection_id:a.collection_id,content_version_id:a.content_version_id,
    lineage_id:a.lineage_id,observed_at:a.observed_at,offset:0,max_bytes:65536});
  const read=()=>fetch("/api/v1/memory/read",{method:"POST",headers,body,cache:"no-store"});
  const before=await read();
  const logout=await fetch("/api/daemon/web-session",{method:"DELETE",headers});
  const denied=await read();
  return [before.status,logout.status,denied.status,await denied.text()];
},{session,a});
expect(statuses.slice(0,3)).toEqual([200,204,401]);
for(const field of ["data_base64","observation",a.sha256,a.content_version_id]) expect(statuses[3]).not.toContain(field);
stage="clear reader";
await button("Compare with current").click();
await expect(diff).toHaveCount(0);
await expect(page.getByRole("article",{name:"Memory reader"})).toHaveCount(0);
for(const value of [a.sha256,a.content_version_id,b.content_version_id,removed,added].filter(Boolean))
  await expect(page.locator("body")).not.toContainText(value);
`, readerArgs{"a": p.A, "b": p.B, "removed": removed, "added": added})
}
