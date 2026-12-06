/** A saved, balanced schedule; ordering never depends on observed behavior. */
import type { Arm, Protocol } from "./case_contract.ts";

export type PairPlan = { block: number; scenario: string; repetition: number; arms: Arm[] };
export function randomSequence(seed: number) {
  let state = seed >>> 0;
  return () => {
    state ^= state << 13; state ^= state >>> 17; state ^= state << 5;
    return (state >>> 0) / 0x100000000;
  };
}
export function schedule(protocol: Protocol): PairPlan[] {
  const plans: PairPlan[] = [];
  if (!protocol.confirmation) {
    for (const [index, scenario] of protocol.scenarios.entries()) for (let repetition = 1; repetition <= protocol.repetitions; repetition++)
      plans.push({ block: 1, scenario: scenario.name, repetition,
        arms: (index + repetition) % 2 ? ["baseline", "nil-person-state"] : ["nil-person-state", "baseline"] });
  } else {
    const next = randomSequence(protocol.confirmation.order_seed);
    for (let repetition = 1; repetition <= protocol.repetitions; repetition++) {
      const indices = protocol.scenarios.map((_, index) => index);
      for (let i = indices.length - 1; i > 0; i--) {
        const j = Math.floor(next() * (i + 1)); [indices[i], indices[j]] = [indices[j]!, indices[i]!];
      }
      for (const index of indices) plans.push({
        block: Math.ceil(repetition / (protocol.repetitions / protocol.confirmation.blocks)),
        scenario: protocol.scenarios[index]!.name, repetition,
        arms: (index + repetition) % 2 ? ["baseline", "nil-person-state"] : ["nil-person-state", "baseline"],
      });
    }
  }
  return plans;
}
