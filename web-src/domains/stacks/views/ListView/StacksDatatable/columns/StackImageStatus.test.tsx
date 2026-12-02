import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { vi } from 'vitest';

import { withTestQueryProvider } from '@/core/query/test-support/withTestQuery';

import { getStackImagesStatus } from './getStackImagesStatus';
import { StackImageStatus } from './StackImageStatus';

vi.mock('./getStackImagesStatus');

it('shows the current image status and lets the user recheck it', async () => {
  const check = vi.mocked(getStackImagesStatus);
  check
    .mockResolvedValueOnce({ Status: 'outdated', Message: '' })
    .mockResolvedValueOnce({ Status: 'updated', Message: '' });
  const user = userEvent.setup();
  const Indicator = withTestQueryProvider(StackImageStatus);
  render(<Indicator environmentId={2} stackId={7} />);

  expect(screen.getByText('Unknown')).toBeVisible();
  expect(check).not.toHaveBeenCalled();
  await user.click(
    screen.getByRole('button', { name: /Image status unknown/ })
  );
  expect(await screen.findByText('Update available')).toBeVisible();

  await user.click(
    screen.getByRole('button', { name: /Image update available/ })
  );
  expect(await screen.findByText('Up to date')).toBeVisible();
  expect(check).toHaveBeenCalledTimes(2);
  expect(check).toHaveBeenLastCalledWith(7);
});
