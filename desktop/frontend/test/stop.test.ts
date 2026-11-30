import { expect, test } from "vitest";
import { check, open } from "../src/stop/target";

test("dialog binds the run and request id at open", () => {
  let n = 0;
  expect(open({ id: "A", status: "running" }, () => "req-" + ++n)).toEqual({ runID: "A", requestID: "req-1" });
  expect(open({ id: "A", status: "completed" }, () => "x")).toBeNull();
  expect(open(null, () => "x")).toBeNull();
});

test("a newer run or a finished run invalidates the dialog", () => {
  const d = { runID: "A", requestID: "r" };
  expect(check(d, { id: "A", status: "running" })).toBe("ok");
  expect(check(d, { id: "B", status: "running" })).toBe("changed");
  expect(check(d, { id: "A", status: "cancelled" })).toBe("finished");
  expect(check(d, null)).toBe("finished");
});
