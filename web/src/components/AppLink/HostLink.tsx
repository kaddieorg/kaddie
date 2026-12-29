import type { ReactNode } from 'react';

/** The address of a page on a registered git host. Only `pullRequestLink` makes one, after it checked the address. */
export type CheckedHref = string & { readonly __brand: 'CheckedHref' };

/** A link to a page on a git host, in a new tab. */
export function HostLink({ href, className, children }: { href: CheckedHref; className?: string; children: ReactNode }) {
  return (
    <a href={href} className={className} target="_blank" rel="noopener noreferrer">
      {children}
    </a>
  );
}
