import { useRef } from 'react';
import { createRequestGeneration } from '../utils/requestGeneration';

export function useServerRequest() {
  const generation = useRef(createRequestGeneration());
  return generation.current;
}
