import { useState, type FormEvent } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import type { ColumnDef } from '@tanstack/react-table'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { toast } from 'sonner'
import { ApiError, api, nextCursor, type PortSet } from '@/api/client'
import { queries } from '@/api/queries'
import { DataTable } from '@/components/data-table'
import { formatTime } from '@/components/domain'
import { PageHeader } from '@/components/layout'
import { useCursorPagination } from '@/components/pagination'
import { ErrorState, LoadingState } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Button, buttonVariants } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import {
  Dialog,
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'

const columns: ColumnDef<PortSet>[] = [
  {
    header: 'Name',
    cell: ({ row }) => (
      <Link
        to={`/port-sets/${row.original.id}`}
        className="font-medium text-primary hover:underline"
      >
        {row.original.attributes.name}
      </Link>
    ),
  },
  { header: 'TCP ports', cell: ({ row }) => <code>{row.original.attributes.ports}</code> },
  {
    header: 'Status',
    cell: ({ row }) =>
      row.original.attributes.archived_at ? <Badge variant="secondary">Archived</Badge> : 'Active',
  },
  { header: 'Updated', cell: ({ row }) => formatTime(row.original.attributes.updated_at) },
]

export function PortSetsPage() {
  const page = useCursorPagination()
  const query = useQuery(queries.portSets(50, page.cursor))
  const next = nextCursor(query.data?.links?.next)
  return (
    <>
      <PageHeader
        title="Port sets"
        description="Save TCP port lists and reuse them across scan plans."
        action={
          <Link to="/port-sets/new" className={buttonVariants({})}>
            Create port set
          </Link>
        }
      />
      {query.isPending ? (
        <LoadingState />
      ) : query.error ? (
        <ErrorState error={query.error} retry={() => query.refetch()} />
      ) : (
        <DataTable
          data={query.data.data}
          columns={columns}
          emptyTitle="No port sets yet"
          emptyDescription="Create a port set to select it in a scan plan."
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

export function PortSetNewPage() {
  return <PortSetForm />
}

export function PortSetDetailPage() {
  const { id = '' } = useParams()
  const query = useQuery(queries.portSet(id))
  if (query.isPending) return <LoadingState />
  if (query.error) return <ErrorState error={query.error} retry={() => query.refetch()} />
  const portSet = query.data.data
  return (
    <PortSetForm
      key={`${portSet.id}-${portSet.attributes.revision}`}
      portSet={portSet}
      reload={() => query.refetch()}
    />
  )
}

function PortSetForm({ portSet, reload }: { portSet?: PortSet; reload?: () => void }) {
  const navigate = useNavigate()
  const client = useQueryClient()
  const saved = portSet?.attributes
  const [name, setName] = useState(saved?.name ?? '')
  const [ports, setPorts] = useState(saved?.ports ?? '')
  const [archiveOpen, setArchiveOpen] = useState(false)
  const archived = !!saved?.archived_at
  const mutation = useMutation({
    mutationFn: (archive: boolean) => {
      if (!portSet) return api.createPortSet({ name: name.trim(), ports: ports.trim() })
      const revision = portSet.attributes.revision
      return api.updatePortSet(
        portSet.id,
        archive
          ? { revision, archived: true }
          : { revision, name: name.trim(), ports: ports.trim() },
      )
    },
    onSuccess: async ({ data }) => {
      client.setQueryData(queries.portSet(data.id).queryKey, { data })
      await Promise.all([
        client.invalidateQueries({ queryKey: ['port-sets'] }),
        client.invalidateQueries({ queryKey: ['plans'] }),
        client.invalidateQueries({ queryKey: ['plan'] }),
      ])
      setArchiveOpen(false)
      toast.success(data.attributes.archived_at ? 'Port set archived' : 'Port set saved')
      if (!portSet) navigate(`/port-sets/${data.id}`)
    },
    onError: () => setArchiveOpen(false),
  })
  const stale = mutation.error instanceof ApiError && mutation.error.status === 409

  function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (!archived && !stale && !mutation.isPending && name.trim() && ports.trim()) {
      mutation.mutate(false)
    }
  }

  return (
    <>
      <PageHeader
        title={saved?.name ?? 'Create port set'}
        description={
          saved
            ? `Revision ${saved.revision} · ${archived ? 'Archived' : 'Active'}`
            : 'Name a list of TCP ports that scan plans can share.'
        }
      />
      <Card className="max-w-2xl">
        <CardContent>
          <form className="space-y-5" onSubmit={save}>
            <fieldset className="space-y-5" disabled={archived || mutation.isPending}>
              <label className="block space-y-2 text-sm font-medium">
                <span>Name</span>
                <Input value={name} onChange={(event) => setName(event.target.value)} required />
              </label>
              <label className="block space-y-2 text-sm font-medium">
                <span>TCP ports</span>
                <Input
                  value={ports}
                  onChange={(event) => setPorts(event.target.value)}
                  placeholder="22,80,443,8000-8002"
                  required
                />
              </label>
            </fieldset>
            {saved && !archived && (
              <p className="text-sm text-muted-foreground">
                Saved changes apply to future executions of plans that use this set.
              </p>
            )}
            {mutation.error && (
              <div role="alert" className="space-y-2 text-sm text-destructive">
                <p>
                  {stale
                    ? 'This port set changed. Reload its latest revision.'
                    : mutation.error.message}
                </p>
                {stale && reload && (
                  <Button type="button" variant="outline" onClick={reload}>
                    Reload port set
                  </Button>
                )}
              </div>
            )}
            <div className="flex flex-wrap gap-2">
              {!archived && (
                <Button type="submit" disabled={mutation.isPending || stale}>
                  {mutation.isPending ? 'Saving…' : saved ? 'Save port set' : 'Create port set'}
                </Button>
              )}
              {saved && !archived && (
                <Dialog open={archiveOpen} onOpenChange={setArchiveOpen}>
                  <DialogTrigger
                    render={
                      <Button
                        type="button"
                        variant="outline"
                        disabled={stale || mutation.isPending}
                      />
                    }
                  >
                    Archive port set
                  </DialogTrigger>
                  <DialogContent>
                    <DialogHeader>
                      <DialogTitle>Archive {saved.name}?</DialogTitle>
                      <DialogDescription>
                        Plans using this set will need a different set for future executions.
                      </DialogDescription>
                    </DialogHeader>
                    <DialogFooter>
                      <DialogClose render={<Button variant="outline" />}>Cancel</DialogClose>
                      <Button
                        variant="destructive"
                        disabled={mutation.isPending}
                        onClick={() => mutation.mutate(true)}
                      >
                        Archive port set
                      </Button>
                    </DialogFooter>
                  </DialogContent>
                </Dialog>
              )}
              <Link to="/port-sets" className={buttonVariants({ variant: 'outline' })}>
                Back to port sets
              </Link>
            </div>
          </form>
        </CardContent>
      </Card>
    </>
  )
}
