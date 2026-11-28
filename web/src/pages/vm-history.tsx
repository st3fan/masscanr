import { useQuery } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import { Link } from 'react-router-dom'
import { nextCursor, type VMHistoryEntry } from '@/api/client'
import { queries } from '@/api/queries'
import { DataTable } from '@/components/data-table'
import { formatTime, providerName, StatusBadge } from '@/components/domain'
import { PageHeader } from '@/components/layout'
import { useCursorPagination } from '@/components/pagination'
import { ErrorState, LoadingState } from '@/components/states'

const columns: ColumnDef<VMHistoryEntry>[] = [
  {
    header: 'Public IP',
    cell: ({ row }) => {
      const { ip } = row.original.attributes
      return ip ? <code>{ip}</code> : <span className="text-muted-foreground">Unknown</span>
    },
  },
  {
    header: 'Scan run',
    cell: ({ row }) => {
      const { run_id: runID } = row.original.attributes
      return (
        <Link
          to={`/runs/${encodeURIComponent(runID)}`}
          aria-label={`View scan run ${runID}`}
          className="font-mono font-medium text-primary hover:underline"
        >
          {runID.length > 12 ? `${runID.slice(0, 12)}…` : runID}
        </Link>
      )
    },
  },
  {
    header: 'Provider / Region',
    cell: ({ row }) => {
      const { provider, region } = row.original.attributes
      return (
        <>
          <div>{providerName(provider)}</div>
          <div className="text-xs text-muted-foreground">{region || 'Unknown'}</div>
        </>
      )
    },
  },
  {
    header: 'Instance ID / Slot',
    cell: ({ row }) => {
      const { instance_id: instanceID, slot } = row.original.attributes
      return (
        <>
          <code>{instanceID}</code>
          <div className="text-xs text-muted-foreground">Slot {slot ?? 'unknown'}</div>
        </>
      )
    },
  },
  {
    header: 'Instance type / Image',
    cell: ({ row }) => {
      const { instance_type: instanceType, image } = row.original.attributes
      return (
        <>
          <div>{instanceType || 'Unknown'}</div>
          <div className="text-xs text-muted-foreground">{image || 'Unknown'}</div>
        </>
      )
    },
  },
  {
    header: 'State',
    cell: ({ row }) => <StatusBadge phase={row.original.attributes.state} />,
  },
  {
    header: 'Cleanup',
    cell: ({ row }) => row.original.attributes.cleanup || 'Unknown',
  },
  {
    header: 'First recorded',
    cell: ({ row }) => formatTime(row.original.attributes.first_seen_at ?? undefined),
  },
  {
    header: 'Last recorded',
    cell: ({ row }) => formatTime(row.original.attributes.last_seen_at ?? undefined),
  },
]

export function VMHistoryPage() {
  const page = useCursorPagination()
  const query = useQuery(queries.vmHistory(50, page.cursor))
  const next = nextCursor(query.data?.links?.next)
  return (
    <>
      <PageHeader
        title="VM History"
        description="Cloud instances recorded by this controller, including deleted VMs and their last known public IP."
      />
      {query.isPending ? (
        <LoadingState />
      ) : query.error ? (
        <ErrorState error={query.error} retry={() => query.refetch()} />
      ) : (
        <DataTable
          data={query.data.data}
          columns={columns}
          emptyTitle="No VMs recorded"
          emptyDescription="VMs appear here when the controller records or recovers their instance details."
          previous={page.hasPrevious}
          next={!!next}
          onPrevious={page.previous}
          onNext={() => {
            if (next) page.next(next)
          }}
        />
      )}
    </>
  )
}
