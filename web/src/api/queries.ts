import { queryOptions } from '@tanstack/react-query'
import { api } from './client'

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
  runs: (limit = 100, after?: string) =>
    queryOptions({
      queryKey: ['runs', limit, after],
      queryFn: ({ signal }) => api.runs({ limit, after }, signal),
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
  results: (params: Record<string, string | number | undefined>) =>
    queryOptions({
      queryKey: ['results', params],
      queryFn: ({ signal }) => api.results(params, signal),
    }),
}
