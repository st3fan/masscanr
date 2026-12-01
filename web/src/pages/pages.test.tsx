import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, cleanup, fireEvent, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter, Route, Routes } from 'react-router-dom'
import type { VMHistoryEntry } from '@/api/client'
import { AppLayout } from '@/components/layout'
import { TargetsPage } from './targets'
import { ResultsPage } from './results'
import { RunDetailPage } from './runs'
import { VMHistoryPage } from './vm-history'

beforeEach(() => {
  window.history.replaceState({}, '', '/')
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/vnd.api+json' },
  })
}
function renderPage(component: React.ReactNode, path = '/') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path]}>{component}</MemoryRouter>
    </QueryClientProvider>,
  )
}
it('shows server-provided targets and their detail navigation', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockResolvedValue(
      respond({
        data: [
          {
            type: 'targets',
            id: 't-1',
            attributes: {
              name: 'External network',
              entries: [],
              revision: 1,
              updated_at: '2026-01-01T00:00:00Z',
            },
          },
        ],
      }),
    ),
  )
  renderPage(<TargetsPage />)
  const link = await screen.findByRole('link', { name: 'External network' })
  expect(link.getAttribute('href')).toBe('/targets/t-1')
})
it('explains that missing results do not imply closed ports', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockResolvedValue(respond({ data: [], meta: { absence: 'unknown' } })),
  )
  renderPage(<ResultsPage />, '/results?run_id=run-1')
  await waitFor(() => expect(screen.getByText('No matching observations')).toBeTruthy())
  expect(screen.getByText(/does not establish that ports are closed/i)).toBeTruthy()
})

it('shows service evidence without interpreting a remote title as markup', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockResolvedValue(
      respond({
        data: [
          {
            type: 'scan-results',
            id: 'discovered-result',
            attributes: {
              ip: '192.0.2.10',
              port: 8443,
              protocol: 'tcp',
              run_id: 'run-1',
              observations: 1,
              coverage: 'complete',
              banner_discovery: {
                state: 'identified',
                observed_at: '2026-01-01T00:00:00Z',
                evidence: [
                  {
                    protocol: 'https',
                    tool: 'httpx fixture',
                    status_code: 200,
                    title: '<img src=x>',
                    server: 'nginx',
                    technologies: ['WordPress'],
                  },
                ],
              },
            },
          },
        ],
      }),
    ),
  )
  renderPage(<ResultsPage />)
  const row = await screen.findByRole('row', { name: /192\.0\.2\.10/ })
  await userEvent.click(within(row).getByText('HTTPS', { exact: true }))
  expect(within(row).getByText('HTTPS 200')).toBeTruthy()
  expect(within(row).getByText('Detected technologies WordPress')).toBeTruthy()
  expect(within(row).getByText('<img src=x>')).toBeTruthy()
  expect(within(row).queryByRole('img')).toBeNull()
})

it('identifies a seeded finding as sample data', async () => {
  vi.stubGlobal(
    'fetch',
    vi.fn().mockResolvedValue(
      respond({
        data: [
          {
            type: 'scan-results',
            id: 'sample-result',
            attributes: {
              ip: '192.168.1.12',
              port: 5432,
              protocol: 'tcp',
              run_id: 'run-1',
              observations: 1,
              coverage: 'partial',
              sample: true,
            },
          },
        ],
      }),
    ),
  )
  renderPage(<ResultsPage />)
  const row = await screen.findByRole('row', { name: /192\.168\.1\.12/ })
  expect(within(row).getByText('Sample')).toBeTruthy()
  expect(within(row).getByRole('link').getAttribute('href')).toBe('/runs/run-1')
})

it('shows recorded VMs across runs and follows history pages and scan links', async () => {
  const attributes = {
    run_id: 'run-1',
    instance_id: '1234567',
    ip: '192.0.2.10',
    provider: 'digitalocean',
    region: 'nyc3',
    instance_type: 's-1vcpu-1gb',
    image: 'fedora-44-x64',
    slot: 1,
    state: 'shutdown',
    cleanup: 'complete',
    first_seen_at: '2026-01-01T00:00:00Z',
    last_seen_at: '2026-01-01T00:15:00Z',
  }
  const deleted: VMHistoryEntry = {
    type: 'vm-history',
    id: 'run-1/1234567',
    attributes,
  }
  const replacement: VMHistoryEntry = {
    type: 'vm-history',
    id: 'run-1/7654321',
    attributes: { ...attributes, instance_id: '7654321', ip: '192.0.2.11' },
  }
  const failed: VMHistoryEntry = {
    type: 'vm-history',
    id: 'run-2/vultr-instance',
    attributes: {
      ...attributes,
      run_id: 'run-2',
      instance_id: 'vultr-instance',
      ip: '',
      provider: 'vultr',
      region: 'atl',
      instance_type: 'vc2-1c-1gb',
      image: '',
      state: 'failed',
      cleanup: 'incomplete',
      first_seen_at: null,
      last_seen_at: null,
    },
  }
  const next = '/v1/vm-history?limit=50&after=second-page'
  const fetch = vi.fn((path: string) =>
    Promise.resolve(
      path === next
        ? respond({ data: [failed] })
        : respond({ data: [deleted, replacement], links: { next } }),
    ),
  )
  vi.stubGlobal('fetch', fetch)
  renderPage(
    <Routes>
      <Route element={<AppLayout />}>
        <Route index element={<p>Overview page</p>} />
        <Route path="vm-history" element={<VMHistoryPage />} />
        <Route path="runs/run-2" element={<h1>Scan run detail</h1>} />
      </Route>
    </Routes>,
  )
  await userEvent.click(screen.getByRole('link', { name: 'VM History' }))
  const row = await screen.findByRole('row', { name: /192\.0\.2\.10/ })
  expect(within(row).getByText('DigitalOcean')).toBeTruthy()
  expect(within(row).getByText('nyc3')).toBeTruthy()
  expect(within(row).getByText('s-1vcpu-1gb')).toBeTruthy()
  expect(within(row).getByText('fedora-44-x64')).toBeTruthy()
  expect(within(row).getByText('complete')).toBeTruthy()
  expect(within(row).getByRole('link', { name: 'View scan run run-1' })).toHaveProperty(
    'pathname',
    '/runs/run-1',
  )
  expect(screen.getByRole('row', { name: /192\.0\.2\.11/ })).toBeTruthy()

  await userEvent.click(screen.getByRole('button', { name: 'Next' }))
  const failedRow = await screen.findByRole('row', { name: /vultr-instance/ })
  expect(fetch).toHaveBeenCalledWith(next, expect.anything())
  expect(within(failedRow).getAllByRole('cell')[0].textContent).toBe('Unknown')
  expect(within(failedRow).getByText('Vultr')).toBeTruthy()
  expect(within(failedRow).getByText('incomplete')).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Next' }).hasAttribute('disabled')).toBe(true)
  await userEvent.click(within(failedRow).getByRole('link', { name: 'View scan run run-2' }))
  expect(await screen.findByRole('heading', { name: 'Scan run detail' })).toBeTruthy()
})

const run = {
  type: 'runs',
  id: 'run-1',
  attributes: {
    active: false,
    settled: true,
    phase: 'completed',
    created_at: '2026-01-01T00:00:00Z',
    target_id: 'target-1',
    scan_plan_id: 'plan-1',
    summary: {
      Found: 1,
      ShardCount: 1,
      CompletedShards: 1,
      ScanOutcome: 'complete',
      CleanupOutcome: 'complete',
    },
    preflight: {
      shard_count: 1,
      effective_workers: 1,
      config: { Workers: 1, Provider: 'vultr', Region: 'atl', InstanceType: 'vc2-1c-1gb' },
    },
    worker_snapshots: {},
  },
}

function renderRunDetail() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/runs/run-1']}>
        <Routes>
          <Route path="/runs/:id" element={<RunDetailPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  )
}

function activeRun(phase: string, stopRequested = false) {
  return {
    ...run,
    attributes: {
      ...run.attributes,
      active: true,
      settled: false,
      phase,
      stop_requested: stopRequested,
      summary: {
        ...run.attributes.summary,
        CompletedShards: 0,
        ScanOutcome: '',
        CleanupOutcome: '',
      },
    },
  }
}

it.each(['accepted', 'provisioning', 'booting', 'preparing', 'scanning', 'resuming'])(
  'offers Stop scan during %s',
  async (phase) => {
    vi.stubGlobal(
      'fetch',
      vi.fn((path: string) =>
        Promise.resolve(respond({ data: path.includes('/workers') ? [] : activeRun(phase) })),
      ),
    )
    renderRunDetail()
    expect(await screen.findByRole('button', { name: 'Stop scan' })).toHaveProperty(
      'disabled',
      false,
    )
  },
)

it('confirms stop for the selected run, reports an error, and retries', async () => {
  let current = activeRun('provisioning')
  let stopRequests = 0
  const fetch = vi.fn((path: string) => {
    if (path.endsWith('/stop')) {
      stopRequests++
      if (stopRequests === 1) {
        return Promise.resolve(respond({ errors: [{ detail: 'Stop request unavailable' }] }, 503))
      }
      current = activeRun('provisioning', true)
      return Promise.resolve(respond({ data: current }, 202))
    }
    return Promise.resolve(respond({ data: path.includes('/workers') ? [] : current }))
  })
  vi.stubGlobal('fetch', fetch)
  const firstView = renderRunDetail()
  await userEvent.click(await screen.findByRole('button', { name: 'Stop scan' }))
  let dialog = within(screen.getByRole('dialog', { name: 'Stop this scan?' }))
  await userEvent.click(dialog.getByRole('button', { name: 'Keep running' }))
  expect(stopRequests).toBe(0)
  await userEvent.click(screen.getByRole('button', { name: 'Stop scan' }))
  dialog = within(screen.getByRole('dialog', { name: 'Stop this scan?' }))
  await userEvent.click(dialog.getByRole('button', { name: 'Stop scan' }))
  expect(await dialog.findByRole('alert')).toHaveProperty('textContent', 'Stop request unavailable')
  await userEvent.click(dialog.getByRole('button', { name: 'Stop scan' }))
  expect(await screen.findByText(/Stop requested\./)).toHaveProperty('role', 'status')
  expect(screen.queryByRole('button', { name: 'Stop scan' })).toBeNull()
  expect(fetch).toHaveBeenCalledWith(
    '/v1/runs/run-1/stop',
    expect.objectContaining({ method: 'POST', credentials: 'same-origin' }),
  )
  expect(stopRequests).toBe(2)

  firstView.unmount()
  renderRunDetail()
  expect(await screen.findByText(/Stop requested\./)).toHaveProperty('role', 'status')
  expect(stopRequests).toBe(2)
})

it.each([
  ['cleanup', activeRun('cleanup', true)],
  ['settled', run],
])('shows %s status without a stop action', async (stage, current) => {
  vi.stubGlobal(
    'fetch',
    vi.fn((path: string) =>
      Promise.resolve(respond({ data: path.includes('/workers') ? [] : current })),
    ),
  )
  renderRunDetail()
  expect(await screen.findByRole('heading', { name: 'run-1' })).toBeTruthy()
  expect(
    screen.getByText(stage === 'cleanup' ? 'cleanup' : 'completed', { exact: true }),
  ).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Stop scan' })).toBeNull()
})

it('identifies a seeded run and disables artifact downloads', async () => {
  const sample = { ...run, attributes: { ...run.attributes, sample: true } }
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockImplementation((path: string) =>
        Promise.resolve(respond({ data: path.includes('/workers') ? [] : sample })),
      ),
  )
  renderRunDetail()
  expect(await screen.findByText('Sample scan run')).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Download CSV' }).hasAttribute('disabled')).toBe(true)
})

it('offers CSV and JSONL for a completed run and shows a missing-file error', async () => {
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockImplementation((path: string) =>
        path.includes('/workers')
          ? Promise.resolve(respond({ data: [] }))
          : path.endsWith('/exports/csv')
            ? Promise.resolve(
                new Response(
                  JSON.stringify({ errors: [{ status: '409', detail: 'saved export missing' }] }),
                  { status: 409, headers: { 'Content-Type': 'application/vnd.api+json' } },
                ),
              )
            : Promise.resolve(respond({ data: run })),
      ),
  )
  renderRunDetail()
  const csv = await screen.findByRole('button', { name: 'Download CSV' })
  expect(csv.hasAttribute('disabled')).toBe(false)
  expect(screen.getByRole('button', { name: 'Download JSONL' }).hasAttribute('disabled')).toBe(
    false,
  )
  csv.focus()
  await userEvent.keyboard('{Enter}')
  expect(await screen.findByRole('alert')).toHaveProperty('textContent', 'saved export missing')
})

it('blocks exports for incomplete runs and explains the coverage limit', async () => {
  const failed = {
    ...run,
    attributes: {
      ...run.attributes,
      phase: 'failed',
      summary: { ...run.attributes.summary, ScanOutcome: 'failed' },
    },
  }
  const fetch = vi
    .fn()
    .mockImplementation((path: string) =>
      Promise.resolve(respond(path.includes('/workers') ? { data: [] } : { data: failed })),
    )
  vi.stubGlobal('fetch', fetch)
  renderRunDetail()
  const csv = await screen.findByRole('button', { name: 'Download CSV' })
  expect(csv.hasAttribute('disabled')).toBe(true)
  expect(screen.getByText(/do not establish complete coverage/i)).toBeTruthy()
  fireEvent.click(csv)
  expect(fetch).not.toHaveBeenCalledWith(expect.stringContaining('/exports/'), expect.anything())
})

it('shows DigitalOcean worker details and links current and replacement instances', async () => {
  const digitalOceanRun = {
    ...run,
    attributes: {
      ...run.attributes,
      active: true,
      preflight: {
        ...run.attributes.preflight,
        config: {
          ...run.attributes.preflight.config,
          Provider: 'digitalocean',
          Region: 'tor1',
          InstanceType: 's-1vcpu-1gb',
        },
      },
      worker_snapshots: {
        '1': { slot: 1, id: '123', ip: '192.0.2.10', state: 'scanning', assigned_shards: 2 },
      },
    },
  }
  const history = {
    data: [
      {
        type: 'run-workers',
        id: '122',
        attributes: {
          slot: 1,
          ip: '192.0.2.9',
          state: 'failed',
          cleanup: 'complete',
          created_at: '2026-01-01T00:00:00Z',
        },
      },
      {
        type: 'run-workers',
        id: '123',
        attributes: {
          slot: 1,
          ip: '0.0.0.0',
          state: 'scanning',
          cleanup: 'pending',
          created_at: '2026-01-01T00:05:00Z',
        },
      },
    ],
  }
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockImplementation((path: string) =>
        Promise.resolve(respond(path.includes('/workers') ? history : { data: digitalOceanRun })),
      ),
  )
  renderRunDetail()
  const currentLinks = await screen.findAllByRole('link', {
    name: 'Open DigitalOcean instance 123',
  })
  expect(currentLinks).toHaveLength(2)
  for (const link of currentLinks) {
    expect(link.getAttribute('href')).toBe('https://cloud.digitalocean.com/droplets/123/')
    expect(link.getAttribute('target')).toBe('_blank')
    expect(link.getAttribute('rel')).toBe('noopener noreferrer')
  }
  const previous = screen.getByRole('link', { name: 'Open DigitalOcean instance 122' })
  expect(previous.getAttribute('href')).toBe('https://cloud.digitalocean.com/droplets/122/')
  const table = screen.getByRole('table')
  expect(within(table).getAllByText('DigitalOcean')).toHaveLength(2)
  expect(within(table).getAllByText('tor1')).toHaveLength(2)
  expect(within(table).getAllByText('s-1vcpu-1gb')).toHaveLength(2)
  expect(within(table).getByText('192.0.2.9')).toBeTruthy()
  expect(within(table).getByText('192.0.2.10')).toBeTruthy()
  expect(within(table).queryByText('0.0.0.0')).toBeNull()
})

it('shows Vultr and pending worker details without a generic provider link', async () => {
  const vultrRun = {
    ...run,
    attributes: {
      ...run.attributes,
      active: true,
      worker_snapshots: {
        '1': { slot: 1, id: 'worker-uuid', ip: '192.0.2.10', state: 'scanning' },
        '2': { slot: 2, id: '', ip: '0.0.0.0', state: 'provisioning' },
      },
    },
  }
  vi.stubGlobal(
    'fetch',
    vi.fn().mockImplementation((path: string) =>
      Promise.resolve(
        respond(
          path.includes('/workers')
            ? {
                data: [
                  {
                    type: 'run-workers',
                    id: 'worker-uuid',
                    attributes: {
                      slot: 1,
                      ip: '192.0.2.10',
                      state: 'scanning',
                      cleanup: 'pending',
                      created_at: '2026-01-01T00:00:00Z',
                    },
                  },
                ],
              }
            : { data: vultrRun },
        ),
      ),
    ),
  )
  renderRunDetail()
  expect(await screen.findByText('Worker 2')).toBeTruthy()
  expect(screen.getAllByText('worker-uuid')).toHaveLength(2)
  expect(screen.getAllByText('Pending').length).toBeGreaterThan(0)
  expect(screen.queryByText('0.0.0.0')).toBeNull()
  expect(screen.getAllByText('Vultr').length).toBeGreaterThan(0)
  expect(screen.queryByRole('link', { name: /open vultr instance/i })).toBeNull()
  expect(
    screen.queryAllByRole('link').some((link) => link.getAttribute('href')?.includes('vultr.com')),
  ).toBe(false)
})

it.each([
  ['digitalocean', '123/other'],
  ['other-provider', '123'],
])('does not link an unsupported worker identity (%s, %s)', async (provider, id) => {
  const unsafeRun = {
    ...run,
    attributes: {
      ...run.attributes,
      preflight: {
        ...run.attributes.preflight,
        config: { ...run.attributes.preflight.config, Provider: provider },
      },
      worker_snapshots: { '1': { slot: 1, id, ip: '192.0.2.10', state: 'scanning' } },
    },
  }
  vi.stubGlobal(
    'fetch',
    vi
      .fn()
      .mockImplementation((path: string) =>
        Promise.resolve(respond(path.includes('/workers') ? { data: [] } : { data: unsafeRun })),
      ),
  )
  renderRunDetail()
  expect(await screen.findByText(id)).toBeTruthy()
  expect(screen.queryByRole('link', { name: /open .* instance/i })).toBeNull()
})
