import { createRouter, createWebHistory } from 'vue-router'
import HomeView from './views/HomeView.vue'

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: '/', component: HomeView },
    { path: '/activities/:activityId', component: HomeView },
    { path: '/screen', component: () => import('./views/ScreenView.vue') },
    { path: '/admin', component: () => import('./views/AdminView.vue') },
    { path: '/privacy', component: () => import('./views/LegalView.vue'), props: { kind: 'privacy' } },
    { path: '/terms', component: () => import('./views/LegalView.vue'), props: { kind: 'terms' } },
    {
      path: '/:pathMatch(.*)*',
      component: () => import('./views/NotFoundView.vue'),
    },
  ],
})
