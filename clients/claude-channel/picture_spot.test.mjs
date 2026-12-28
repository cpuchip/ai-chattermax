import test from "node:test";
import assert from "node:assert/strict";
import { formatPictureSpotLine } from "./files.mjs";

test("formatPictureSpotLine gives agents the picture name, id, spot number, and plain region words", () => {
  const line = formatPictureSpotLine({
    noteId: "n1",
    attachmentId: "att-42",
    attachmentName: "jetty-sketch.png",
    spotNum: 1,
    xPct: 22,
    yPct: 48,
    region: "left middle",
  });
  assert.equal(line, "[on picture id=att-42 name=jetty-sketch.png spot=1 about left middle]");
  assert.equal(formatPictureSpotLine(null), "");
});
