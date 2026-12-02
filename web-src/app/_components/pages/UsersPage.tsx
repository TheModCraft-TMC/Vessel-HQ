'use client';

import { useCurrentUser } from '@/core/session/useUser';
import { NewUserForm } from '@/domains/users/ListView/NewUserForm/NewUserForm';
import { UsersDatatable } from '@/domains/users/ListView/UsersDatatable/UsersDatatable';

export function UsersContent() {
  const { isPureAdmin } = useCurrentUser();

  return (
    <>
      {isPureAdmin && <NewUserForm />}
      <UsersDatatable />
    </>
  );
}
