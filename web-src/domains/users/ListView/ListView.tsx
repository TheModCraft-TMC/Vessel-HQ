import { useCurrentUser } from '@/core/session/useUser';
import { PageHeader } from '@/ui/layouts/view-layout';

import { NewUserForm } from './NewUserForm/NewUserForm';
import { UsersDatatable } from './UsersDatatable/UsersDatatable';

export function ListView() {
  const { isPureAdmin } = useCurrentUser();

  return (
    <>
      <PageHeader title="Users" breadcrumbs="User management" reload />

      {isPureAdmin && <NewUserForm />}

      <UsersDatatable />
    </>
  );
}
