import { normalizeLabel } from "./normalize";

/** The 50 US states and DC by postal code, so "TX" and "Texas" are one place part (match.ts head rule, contacts.ts cityPlaces). */
const US_STATES: Readonly<Record<string, string>> = {"al":"alabama","ak":"alaska","az":"arizona","ar":"arkansas","ca":"california","co":"colorado","ct":"connecticut","de":"delaware","fl":"florida","ga":"georgia","hi":"hawaii","id":"idaho","il":"illinois","in":"indiana","ia":"iowa","ks":"kansas","ky":"kentucky","la":"louisiana","me":"maine","md":"maryland","ma":"massachusetts","mi":"michigan","mn":"minnesota","ms":"mississippi","mo":"missouri","mt":"montana","ne":"nebraska","nv":"nevada","nh":"new hampshire","nj":"new jersey","nm":"new mexico","ny":"new york","nc":"north carolina","nd":"north dakota","oh":"ohio","ok":"oklahoma","or":"oregon","pa":"pennsylvania","ri":"rhode island","sc":"south carolina","sd":"south dakota","tn":"tennessee","tx":"texas","ut":"utah","vt":"vermont","va":"virginia","wa":"washington","wv":"west virginia","wi":"wisconsin","wy":"wyoming","dc":"district of columbia"};

/** A normalized place part with a US state's postal code written out in full ("tx" is "texas"); any other part as it is. */
export function canonPlacePart(normalized: string): string {
  return US_STATES[normalized] ?? normalized;
}

/** The state's full name when `text` is a US state or its postal code, else null. */
export function usStateName(text: string): string | null {
  const n = normalizeLabel(text);
  if (n === "") return null;
  const full = US_STATES[n] ?? n;
  return Object.values(US_STATES).includes(full) ? full : null;
}
