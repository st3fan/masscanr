import { queryOptions } from '@tanstack/react-query'
import { api, nextCursor, type PortSet } from './client'

export const queries = {
  targets: (limit = 100, after?: string) =>
    queryOptions({
      queryKey: ['targets', limit, after],
      queryFn: ({ signal }) => api.targets({ limit, after }, signal),
    }),
  plans: (limit = 100, after?: string) =>
    queryOptions({
      queryKey: ['plans', limit, after],
      queryFn: ({ signal }) => api.plans({ limit, after }, signal),
    }),
  portSets: (limit = 100, after?: string) =>
    queryOptions({
      queryKey: ['port-sets', limit, after],
      queryFn: ({ signal }) => api.portSets({ limit, after }, signal),
    }),
  portSet: (id: string) =>
    queryOptions({
      queryKey: ['port-set', id],
      queryFn: ({ signal }) => api.portSet(id, signal),
    }),
  portSetChoices: () =>
    queryOptions({
      queryKey: ['port-sets', 'choices'],
      queryFn: async ({ signal }) => {
        const sets: PortSet[] = []
        let after: string | undefined
        do {
          const page = await api.portSets({ limit: 1000, after }, signal)
          sets.push(...page.data)
          const next = nextCursor(page.links?.next)
          if (next && next === after) throw new Error('The Port Set list returned an invalid page.')
          after = next
        } while (after)
        return sets
      },
    }),
  runs: (limit = 100, after?: string, scanPlanID?: string) =>
    queryOptions({
      queryKey: ['runs', limit, after, scanPlanID],
      queryFn: ({ signal }) =>
        api.runs({ limit, after, 'filter[scan_plan_id]': scanPlanID }, signal),
      refetchInterval: (query) =>
        query.state.data?.data.some((run) => run.attributes.active) ? 5000 : false,
    }),
  activeRuns: () =>
    queryOptions({
      queryKey: ['runs', 'active'],
      queryFn: ({ signal }) => api.runs({ active: 'true' }, signal),
      refetchInterval: 5000,
    }),
  runWorkers: (id: string, limit = 100, after?: string) =>
    queryOptions({
      queryKey: ['run-workers', id, limit, after],
      queryFn: ({ signal }) => api.runWorkers(id, { limit, after }, signal),
    }),
  vmHistory: (limit = 100, after?: string) =>
    queryOptions({
      queryKey: ['vm-history', limit, after],
      queryFn: ({ signal }) => api.vmHistory({ limit, after }, signal),
    }),
  resultSummary: () =>
    queryOptions({
      queryKey: ['result-summary'],
      queryFn: ({ signal }) => api.resultSummary(signal),
    }),
  results: (params: Record<string, string | number | undefined>) =>
    queryOptions({
      queryKey: ['results', params],
      queryFn: ({ signal }) => api.results(params, signal),
    }),
}
