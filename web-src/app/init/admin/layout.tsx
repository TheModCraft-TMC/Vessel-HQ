'use client';

import type { ReactNode } from 'react';

import { QueryProvider } from '@/core/query';

// First-run setup runs before any account exists, so it must not use the
// console providers, which render nothing until a signed-in user loads.
// Client layout: the query client cannot cross the server/client boundary.
export default function InitAdminLayout({ children }: { children: ReactNode }) {
  return <QueryProvider>{children}</QueryProvider>;
}
