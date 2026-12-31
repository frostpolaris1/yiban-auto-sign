import { AppShell } from '@/components/shell/AppShell'
import { NotifyInbox } from '@/features/notify/InboxDrawer'
import { GlobalSearch } from '@/features/search/GlobalSearch'

export function AdminShell() {
  return (
    <AppShell
      renderInbox={(me) => <NotifyInbox me={me} />}
      renderSearch={(me) => <GlobalSearch me={me} />}
    />
  )
}
