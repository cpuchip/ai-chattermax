import test from "node:test";
import assert from "node:assert/strict";
import { formatPictureSpotLine } from "./files.mjs";

test("formatPictureSpotLine gives agents picture name, id, spot, region, percentages, and handles removed pictures", () => {
  const line = formatPictureSpotLine({
    noteId: "n1",
    attachmentId: "att-42",
    attachmentName: "jetty-sketch.png",
    spotNum: 1,
    xPct: 22.4,
    yPct: 48.2,
    region: "left middle",
  });
  assert.equal(line, "[on picture id=att-42 name=jetty-sketch.png spot=1 about left middle (22%, 48%)]");

  const removedLine = formatPictureSpotLine({
    noteId: "n2",
    attachmentId: "att-42",
    attachmentName: "",
    spotNum: 2,
    xPct: 50,
    yPct: 50,
    region: "center",
    removed: true,
  });
  assert.equal(removedLine, "[on picture id=att-42 removed spot=2]");
  assert.equal(formatPictureSpotLine(null), "");
});
