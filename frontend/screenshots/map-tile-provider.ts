import { execFile } from "node:child_process";
import { mkdir, readFile } from "node:fs/promises";
import { createServer, type Server } from "node:https";
import type { AddressInfo } from "node:net";
import path from "node:path";
import { promisify } from "node:util";
import { fileURLToPath } from "node:url";
const exec = promisify(execFile);
const repository = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..");
const tilePNG =
  "iVBORw0KGgoAAAANSUhEUgAAAQAAAAEACAIAAADTED8xAAAEEElEQVR42u3YwQmFMBBF0fTfkS2Ie5eCNQRxqSBIOggzc2Aa8F0O/Py2n0fQu+7+X9BPWLb1PftPvAYAAAAIAAAAAgAAgAAAACAAAAAIAAAAAgAAgAAAACAAAAAIAAAAAgAAgAAAACAAAAAIAAAAAgAAgAAAACAAAAAIAAAAAgAAgAAAACAAAAAIAAAAAgAAgAAAACAAAAAAAAAAANgfAADsDwAA9gcAAPsDAID9AQDA/gAAYH8AALA/AADYHwAA7A8AAPYHAAD7AwCA/QEAwP4AAGB/AACwPwAA2B8AAOwPAAD2BwAA+wMAgP0BAMD+AABgfwAAsD8AAAAAAAAAAAAAAAIAAIAAAAAgAAAACAAAAAIAAIAAAAAgAAAACABAQgDjZzhX7QBwADgHgHMVAXgEewT7F0gAAAAQAAAABAAAAAEAAEAAAAAQAAAABAAAAAEAAEAAAAAQAAAABAAAAAEAAEAAAAAQAAAABAAAAAEAAEAAAAAQAAAABAAAAAEAAEAAAAAQAAAABAAAAAEAAAAAAAAAwP4AAGB/AACwPwAA2B8AAOwPAAD2BwAA+wMAgP0BAMD+AABgfwAAsD8AANgfAADsDwAA9gcAAPsDAID9AQDA/gAAYH8AALA/AADYHwAA7A8AAPYHAAD7AwCA/QEAAAAAAAAAAAAAEAAAAAQAAAABAABAAAAAEAAAAAQAAAABAABAAAASAvgaRLwxQNyvsP/cA8DVBuAnkJ9A3gACAACAAAAAIAAAAAgAAAACAACAAAAAIAAAAAgAAAACAACAAAAAIAAAAAgAAAACAACAAAAAIAAAAAgAAAACAACAAAAAIAAAAAgAAAACAACAAAAAIAAAAAgAAAAAAAAAAPYHAAD7AwCA/QEAwP4AAGB/AACwPwAA2B8AAOwPAAD2BwAA+wMAgP0BAMD+AABgfwAAsD8AANgfAADsDwAA9gcAAPsDAID9AQDA/gAAYH8AALA/AADYHwAA7A8AAAAAAAAAAAAAgAAAACAAAAAIAAAAAgAAgAAAACAAAAAIAAAAAgCQEMD4Gc5VOwAcAM4B4FxFAB7BHsH+BRIAAAAEAAAAAQAAQAAAABAAAAAEAAAAAQAAQAAAABAAAAAEAAAAAQAAQAAAABAAAAAEAAAAAQAAQAAAABAAAAAEAAAAAQAAQAAAABAAAAAEAAAAAQAAQAAAAAAAAAAAsD8AANgfAADsDwAA9gcAAPsDAID9AQDA/gAAYH8AALA/AADYHwAA7A8AAPYHAAD7AwCA/QEAwP4AAGB/AACwPwAA2B8AAOwPAAD2BwAA+wMAgP0BAMD+AABgfwAAAAAAAAAAAAAABAAAAAEAAEAAAAAQAAAABAAAAAEAAEAAAAAQAAAABAAgFYAHCWia2leX7zIAAAAASUVORK5CYII=";

/**
 * A synthetic HTTPS tile provider that the daemon reaches through the real tile
 * route. Count its requests, or make it answer 404, through the returned state.
 */
export async function startTileProvider(workspace: string, env: NodeJS.ProcessEnv) {
  await mkdir(path.join(workspace, "tls"));
  await exec("go", ["run", "./frontend/screenshots/tile-tls.go", path.join(workspace, "tls")], {
    cwd: repository,
    env,
    timeout: 180_000,
  });
  const state = { requests: 0, fails: false };
  const server: Server = createServer(
    {
      key: await readFile(path.join(workspace, "tls", "leaf.key")),
      cert: await readFile(path.join(workspace, "tls", "leaf.pem")),
    },
    (_request, response) => {
      state.requests++;
      if (state.fails) {
        response.writeHead(404).end();
        return;
      }
      response.writeHead(200, { "Content-Type": "image/png" }).end(Buffer.from(tilePNG, "base64"));
    },
  );
  await new Promise<void>((resolve) =>
    server.listen(process.env.DOCBANK_FIXED_EPOCH ? 18765 : 0, "127.0.0.1", resolve),
  );
  return { server, state, host: `127.0.0.1:${(server.address() as AddressInfo).port}` };
}
