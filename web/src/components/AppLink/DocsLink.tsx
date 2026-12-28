import type { ReactNode } from 'react';

/**
 * A link to a documentation page that is not written yet. It leads nowhere; what it does instead is up to the page.
 */
export function DocsLink({ onClick, children }: { onClick: () => void; children: ReactNode }) {
  return (
    <a
      href="#"
      data-do="docs"
      onClick={(e) => {
        e.preventDefault();
        onClick();
      }}
    >
      {children}
    </a>
  );
}
