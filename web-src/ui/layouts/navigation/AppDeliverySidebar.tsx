import type { ReactNode } from 'react';
import { Database, GitBranch } from 'lucide-react';

import { SidebarItem } from './SidebarItem';
import { SidebarSection } from './SidebarSection';

/** `children` adds items after the built-in ones, such as extension pages. */
export function AppDeliverySidebar({ children }: { children?: ReactNode }) {
  return (
    <SidebarSection title="App Delivery">
      <SidebarItem
        label="Workflows"
        to="/workflows"
        icon={GitBranch}
        data-cy="portainerSidebar-workflows"
      />

      <SidebarItem
        label="Sources"
        to="/sources"
        icon={Database}
        data-cy="portainerSidebar-sources"
      />
      {children}
    </SidebarSection>
  );
}
