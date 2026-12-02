import { Table } from '@tanstack/react-table';

import { TableSettingsMenu } from '@/ui/components/data-table';
import { TableSettingsMenuAutoRefresh } from '@/ui/components/data-table/TableSettingsMenuAutoRefresh';
import { ColumnVisibilityMenu } from '@/ui/components/data-table/ColumnVisibilityMenu';

import { NodeRowData, NodesTableSettings } from './types';

export function TableSettings({
  settings,
  table,
}: {
  settings: NodesTableSettings;
  table: Table<NodeRowData>;
}) {
  return (
    <>
      <ColumnVisibilityMenu<NodeRowData>
        table={table}
        onChange={(hiddenColumns) => settings.setHiddenColumns(hiddenColumns)}
        value={settings.hiddenColumns}
      />
      <TableSettingsMenu>
        <TableSettingsMenuAutoRefresh
          value={settings.autoRefreshRateMS}
          onChange={(value) => settings.setAutoRefreshRate(value)}
        />
      </TableSettingsMenu>
    </>
  );
}
