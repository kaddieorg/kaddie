import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';

import { App } from './App';
import './styles/tokens.css';
import './styles/app.css';
import { createServices, ServicesProvider } from './services';

const root = document.getElementById('root');
if (!root) throw new Error('index.html has no #root');

const services = createServices();

createRoot(root).render(
  <StrictMode>
    <ServicesProvider services={services}>
      <BrowserRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <App />
      </BrowserRouter>
    </ServicesProvider>
  </StrictMode>,
);
