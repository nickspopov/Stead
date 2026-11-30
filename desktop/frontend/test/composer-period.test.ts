import { expect, test } from "vitest";
import { periodShortcut } from "../src/composer/keys";

test("a quick second space after a word becomes a period", () => {
  expect(periodShortcut("hello ", 6, 6, 200)).toBe(6);
  expect(periodShortcut("salute 42 ", 10, 10, 100)).toBe(10);
});

test("no period after punctuation, at the start, on a selection or after a pause", () => {
  expect(periodShortcut("hello. ", 7, 7, 100)).toBeNull();
  expect(periodShortcut(" ", 1, 1, 100)).toBeNull();
  expect(periodShortcut("hello ", 2, 6, 100)).toBeNull();
  expect(periodShortcut("hello ", 6, 6, 900)).toBeNull();
  expect(periodShortcut("hello", 5, 5, 100)).toBeNull();
});
