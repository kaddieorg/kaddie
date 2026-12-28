/* The Cluster page's engine, kept while the person is on another page, so that they come back to what they
   left: the clicked object, the zoom and the place. */
import { ClusterEngine } from './engine/engine';

export interface ClusterMemory {
  engine: () => ClusterEngine;
  /** Drops it, as on sign-out. */
  forget: () => void;
}

export function createClusterMemory(): ClusterMemory {
  let engine: ClusterEngine | null = null;
  return {
    engine: () => (engine ??= new ClusterEngine()),
    forget: () => {
      engine?.destroy();
      engine = null;
    },
  };
}
