export interface RequestGeneration {
  next(): number;
  isCurrent(ticket: number): boolean;
  invalidate(): number;
}

export function createRequestGeneration(): RequestGeneration;
