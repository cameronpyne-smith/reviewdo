import fs from "node:fs";
import { main } from "@sourcegraph/scip-typescript";

const usageFile = process.env.INDEX_TS_USAGE_FILE;

process.on("exit", () => {
  if (usageFile) {
    fs.writeFileSync(usageFile, String(process.resourceUsage().maxRSS));
  }
});

main();
