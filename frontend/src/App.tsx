import { Suspense, lazy } from 'react'
import { BrowserRouter, Navigate, Route, Routes } from 'react-router-dom'
import { RequireAuth } from '@/components/RequireAuth'
import { RouteFallback } from '@/components/ui/RouteFallback'
import { ApiKeyProvider } from '@/hooks/ApiKeyProvider'
import { I18nProvider } from '@/hooks/I18nProvider'
import { OverviewProvider } from '@/hooks/OverviewProvider'
import { ThemeProvider } from '@/hooks/ThemeProvider'


const LoginPage = lazy(() => import('@/pages/LoginPage').then((module) => ({ default: module.LoginPage })))
const AppLayout = lazy(() => import('@/components/layout/AppLayout').then((module) => ({ default: module.AppLayout })))

const OverviewPage = lazy(() => import('@/pages/OverviewPage').then((module) => ({ default: module.OverviewPage })))
const ProvidersPage = lazy(() => import('@/pages/ProvidersPage').then((module) => ({ default: module.ProvidersPage })))
const ModelPoolPage = lazy(() => import('@/pages/ModelPoolPage').then((module) => ({ default: module.ModelPoolPage })))
const ModelPoolEditorPage = lazy(() => import('@/pages/ModelPoolEditorPage').then((module) => ({ default: module.ModelPoolEditorPage })))
const AccessPage = lazy(() => import('@/pages/AccessPage').then((module) => ({ default: module.AccessPage })))
const AccountsPage = lazy(() => import('@/pages/AccountsPage').then((module) => ({ default: module.AccountsPage })))
const SystemPage = lazy(() => import('@/pages/SystemPage').then((module) => ({ default: module.SystemPage })))
const LogsPage = lazy(() => import('@/pages/LogsPage').then((module) => ({ default: module.LogsPage })))
const UsagePage = lazy(() => import('@/pages/UsagePage').then((module) => ({ default: module.UsagePage })))
const KeysPage = lazy(() => import('@/pages/KeysPage').then((module) => ({ default: module.KeysPage })))

export default function App() {
  return (
    <ThemeProvider>
      <I18nProvider>
        <ApiKeyProvider>
          <OverviewProvider>
            <BrowserRouter>
              <Suspense fallback={<RouteFallback />}>
                <Routes>
                  <Route path="/login" element={<LoginPage />} />
                  <Route element={<RequireAuth />}>
                    <Route element={<AppLayout />}>
                      <Route path="/" element={<OverviewPage />} />
                      <Route path="/auth" element={<Navigate to="/accounts" replace />} />
                      <Route path="/providers" element={<ProvidersPage />} />
                      <Route path="/model-pool" element={<ModelPoolPage />} />
                      <Route path="/model-pool/new" element={<ModelPoolEditorPage />} />
                      <Route path="/model-pool/*" element={<ModelPoolEditorPage />} />
                      <Route path="/access" element={<AccessPage />} />
                      <Route path="/accounts" element={<AccountsPage />} />
                      <Route path="/checkins" element={<Navigate to="/accounts" replace />} />
                      <Route path="/usage" element={<UsagePage />} />
                      <Route path="/logs" element={<LogsPage />} />
                      <Route path="/keys" element={<KeysPage />} />
                      <Route path="/system" element={<SystemPage />} />
                      <Route path="*" element={<Navigate to="/" replace />} />
                    </Route>
                  </Route>
                </Routes>
              </Suspense>
            </BrowserRouter>
          </OverviewProvider>
        </ApiKeyProvider>
      </I18nProvider>
    </ThemeProvider>
  )
}
