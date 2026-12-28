import { useLayoutEffect } from 'react';

/* The stylesheet lays the app out on <body> and switches on its classes (with-drawer, plain, ready, snug, tight).
   React owns everything under #root; these classes are the one thing it sets outside it. */
export function useBodyClass(name: string, on: boolean): void {
  useLayoutEffect(() => {
    document.body.classList.toggle(name, on);
    return () => document.body.classList.remove(name);
  }, [name, on]);
}
