import { Layers } from 'lucide-react';
import { Row } from '@tanstack/react-table';

import { useCurrentEnvironment } from '@/core/composition/useCurrentEnvironment';
import { getPlatformType, PlatformType } from '@/domains/environments';
import { useAuthorizations, useIsEdgeAdmin } from '@/core/session/useUser';
import { isBE } from '@/shared/feature-flags/feature-flags.service';
import { Datatable } from '@/ui/components/data-table';
import { defaultGlobalFilterFn } from '@/ui/components/data-table/Datatable';
import { withGlobalFilter } from '@/ui/components/data-table/extend-options/withGlobalFilter';
import { mergeOptions } from '@/ui/components/data-table/extend-options/mergeOptions';
import { withColumnFilters } from '@/ui/components/data-table/extend-options/withColumnFilters';

import {
  isExternalStack,
  isOrphanedStack,
} from '../../../models/view-models/utils';

import { TableActions } from './TableActions';
import { TableSettingsMenus } from './TableSettingsMenus';
import { useStore } from './store';
import { useColumns } from './columns';
import { DecoratedStack } from './types';

export function StacksDatatable({
  onRemove,
  dataset,
}: {
  onRemove: (items: Array<DecoratedStack>) => void;
  dataset: Array<DecoratedStack>;
}) {
  const tableState = useStore();
  const isAdminQuery = useIsEdgeAdmin();
  const { authorized: canManageStacks } = useAuthorizations([
    'PortainerStackCreate',
    'PortainerStackDelete',
  ]);
  const { data: environment } = useCurrentEnvironment();
  const showImageStatus =
    !!environment &&
    getPlatformType(environment.Type, environment.ContainerEngine) ===
      PlatformType.Docker;
  const columns = useColumns(showImageStatus);

  return (
    <Datatable<DecoratedStack>
      key={showImageStatus ? 'with-image-status' : 'without-image-status'}
      settingsManager={tableState}
      title="Stacks"
      titleIcon={Layers}
      renderTableActions={(selectedRows) => (
        <TableActions selectedItems={selectedRows} onRemove={onRemove} />
      )}
      renderTableSettings={(tableInstance) => (
        <TableSettingsMenus
          tableInstance={tableInstance}
          tableState={tableState}
        />
      )}
      columns={columns}
      dataset={dataset}
      isRowSelectable={({ original: item }) =>
        allowSelection(item, isAdminQuery.isAdmin, canManageStacks)
      }
      getRowId={(item) => item.Id.toString()}
      initialTableState={{
        globalFilter: {
          showOrphanedStacks: tableState.showOrphanedStacks,
        },
        columnVisibility: Object.fromEntries(
          tableState.hiddenColumns.map((col) => [col, false])
        ),
      }}
      extendTableOptions={mergeOptions(
        withGlobalFilter(globalFilterFn),
        withColumnFilters(tableState.columnFilters, tableState.setColumnFilters)
      )}
      data-cy="docker-stacks-datatable"
    />
  );
}

function allowSelection(
  item: DecoratedStack,
  isAdmin: boolean,
  canManageStacks: boolean
) {
  if (isExternalStack(item)) {
    return false;
  }

  if ('ReadOnly' in item && item.ReadOnly) {
    return false;
  }

  if (isBE && isOrphanedStack(item) && !isAdmin) {
    return false;
  }

  return isAdmin || canManageStacks;
}

function globalFilterFn(
  row: Row<DecoratedStack>,
  columnId: string,
  filterValue: null | { showOrphanedStacks: boolean; search: string }
) {
  return (
    orphanedFilter(row, filterValue) &&
    defaultGlobalFilterFn(row, columnId, filterValue)
  );
}

function orphanedFilter(
  row: Row<DecoratedStack>,
  filterValue: null | { showOrphanedStacks: boolean; search: string }
) {
  if (filterValue?.showOrphanedStacks) {
    return true;
  }

  return !isOrphanedStack(row.original);
}
