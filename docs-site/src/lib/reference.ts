// Turns the generated reference data into what the pages show. The data comes from the code
// (cmd/sema-app/docs_gen_test.go writes src/generated); nothing here adds facts.

/** Go doc comments start with the field's Go name ("MinWarm is how many…"); the reference
 * shows the description alone ("How many…"), without internal notes about spec digests or ADRs. */
export function fieldDoc(doc: string | undefined): string {
  if (!doc) return "";
  const sentences = doc
    .split(/(?<=\.)\s+/)
    .filter((s) => !/canonical digest|ADR-\d+|CORE-\d+/.test(s));
  let text = sentences.join(" ").replace(/\s*\(ADR-\d+\)/g, "");
  const words = text.split(" ");
  words.shift();
  if (words[0] === "is" || words[0] === "are") words.shift();
  text = words.join(" ");
  return text.charAt(0).toUpperCase() + text.slice(1);
}

export const anchor = (...parts: string[]) => parts.filter(Boolean).join("-");
