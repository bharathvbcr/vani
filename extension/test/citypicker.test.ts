import { describe, expect, test } from "bun:test";
import { isCityPicker, jarvisKeyOf } from "../src/contacts";

const f = (label: string, autocomplete = "") => ({ label, autocomplete });

describe("isCityPicker", () => {
  test("plain location wordings and city contact fields are city pickers", () => {
    for (const l of ["Location", "location", "Current location", "Your location", "Where are you located?", "City", "Location (City)", "Current city", "Location *", "LOCATION:"]) expect([l, isCityPicker(f(l))]).toEqual([l, true]);
    expect(isCityPicker(f("Where do you live", "address-level2"))).toBe(true);
  });

  test("a location that is somewhere else, or part of a longer question, is not", () => {
    for (const l of ["Preferred location", "Work location", "Office location", "Preferred work location", "Are you willing to relocate?", "Relocation", "Willing to work from this location", "Location of the role", "Location preference", "", "Country", "Location (Country)"]) expect([l, isCityPicker(f(l))]).toEqual([l, false]);
  });

  test("jarvisKeyOf is not widened: a plain Location is still no contact key", () => {
    expect(jarvisKeyOf(f("Location"))).toBe("");
    expect(jarvisKeyOf(f("Current location"))).toBe("");
  });
});
