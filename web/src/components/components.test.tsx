import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { describe, expect, it, vi } from 'vitest';

import { PermissionError } from '../api/errors';
import { routes } from '../routes';
import { createServices } from '../services';
import { apiError, defaultBackend, kubeForbidden, kubeNotFound, renderWithServices, SRECONFIG_PATH, sreConfig, SSAR_PATH } from '../test/harness';
import { AppLink } from './AppLink';
import { CopyLink } from './CopyLink';
import { Forbidden, canIAsk, shellQuote } from './Forbidden';
import { HighRiskFlag, reasonOf } from './HighRiskFlag';
import { MODEL_BADGE_TEXT, ModelText } from './ModelBadge';
import { ModeBanner, ModeProvider, useSreMode } from './ModeBanner';
import { ObjectRef, objectRoute } from './ObjectRef';
import { GatedButton, PermissionGate } from './PermissionGate';
import { Text } from './Text';

function signedInServices(backend = defaultBackend()) {
  const services = createServices({ storage: null, fetchFn: backend.fetch });
  services.tokens.set({ idToken: 'kube-token-123', expiresAtMs: Date.now() + 3_600_000 });
  return { services, backend };
}

const cp = (n: number) => String.fromCodePoint(n);

describe('Text', () => {
  it('UT14 renders markup, links and data URLs as inert text', () => {
    const hostile = '<script>window.__pwned=1</script><img src="https://evil.example/p.png"> [a](https://evil.example) data:text/html;base64,AAAA';
    const { container } = render(<Text value={hostile} block />);
    expect(container.textContent).toBe(hostile);
    expect(container.querySelector('script, img, a, iframe')).toBeNull();
    expect(container.querySelector('[src], [href]')).toBeNull();
  });

  it('UT14 shows bidi and zero-width characters as visible escapes and applies none of them', () => {
    const { container } = render(<Text value={`file${cp(0x202e)}txt.exe${cp(0x200b)}`} />);
    expect(container.textContent).toBe('file\\u{202E}txt.exe\\u{200B}'.replace('202e', '202E').replace('200b', '200B'));
    expect(container.textContent).not.toMatch(new RegExp(`[${cp(0x202e)}${cp(0x200b)}]`));
    expect(container.querySelectorAll('.text-escape')).toHaveLength(2);
  });

  it('shows an empty string as such', () => {
    render(<Text value="" />);
    expect(screen.getByText('(empty)')).toBeTruthy();
  });
});

describe('ObjectRef and AppLink', () => {
  it('builds in-app routes from the structured fields', () => {
    expect(objectRoute({ apiGroup: 'apps', kind: 'Deployment', namespace: 'prod', name: 'web' })).toBe('/resources/apps/v1/deployments/prod/web');
    expect(objectRoute({ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'web-1' })).toBe('/resources/core/v1/pods/prod/web-1');
    expect(objectRoute({ apiGroup: '', kind: 'Node', namespace: '', name: 'n1' })).toBe('/resources/core/v1/nodes/_/n1');
    expect(objectRoute({ apiGroup: 'apps', resource: 'deployments', version: 'v1', namespace: 'prod', name: 'web' })).toBe('/resources/apps/v1/deployments/prod/web');
    expect(objectRoute({ apiGroup: 'kaddie.org', kind: 'SREProposal', namespace: 'kaddie-system', name: 'p-1' })).toBe('/proposals/p-1');
    expect(objectRoute({ apiGroup: 'example.io', kind: 'Policy', namespace: 'a', name: 'b' })).toBe('/resources/example.io/_/policies/a/b');
  });

  it('UT14 a hostile object name stays a path segment of this UI and never becomes another target', () => {
    const route = objectRoute({ apiGroup: '', kind: 'Pod', namespace: 'prod', name: 'x/../../https://evil.example?a=b#c' });
    expect(route.startsWith('/resources/core/v1/pods/prod/')).toBe(true);
    expect(route).not.toContain('?');
    expect(route).not.toContain('#');
    expect(route.split('/')).toHaveLength(7);
  });

  it('renders a link to the route, a label for an object the viewer cannot read, and a label for one that is gone', () => {
    render(
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <ObjectRef apiGroup="apps" kind="Deployment" namespace="prod" name="web" />
        <ObjectRef apiGroup="" kind="Pod" namespace="prod" name="secret-pod" state="no-access" />
        <ObjectRef apiGroup="" kind="Pod" namespace="prod" name="old-pod" state="not-found" />
        <AppLink to={routes.system()}>System</AppLink>
      </MemoryRouter>,
    );
    expect(screen.getByRole('link', { name: 'Deployment prod/web' }).getAttribute('href')).toBe('/resources/apps/v1/deployments/prod/web');
    expect(screen.queryByRole('link', { name: /secret-pod/ })).toBeNull();
    expect(screen.getByText(/Pod prod\/secret-pod/).closest('span.object-ref')?.textContent).toContain('(no access)');
    expect(screen.getByText(/Pod prod\/old-pod/).closest('span.object-ref')?.textContent).toContain('(not found)');
    expect(screen.getByRole('link', { name: 'System' }).getAttribute('href')).toBe('/system');
  });
});

describe('ModelBadge', () => {
  it('UT14 carries the model-generated badge with the tooltip text', () => {
    const { container } = render(<ModelText value="hello" />);
    const badge = screen.getByRole('note');
    expect(badge.getAttribute('title')).toBe(MODEL_BADGE_TEXT);
    expect(badge.textContent).toContain('Model-generated');
    expect(container.querySelector('[data-model-generated="true"]')?.textContent).toContain('hello');
  });
});

describe('HighRiskFlag', () => {
  it('shows a danger icon with the words High risk and each reason', () => {
    const { container } = render(<HighRiskFlag reasons={['changes the image of deployment prod/web: new code would run with its identity']} />);
    expect(screen.getByText('High risk')).toBeTruthy();
    expect(container.querySelector('svg.danger-icon')?.getAttribute('aria-hidden')).toBe('true');
    expect(screen.getByText(/changes the image of deployment/)).toBeTruthy();
  });
});

describe('HighRiskFlag links', () => {
  it('links a catalogue reason to its protection in the policy viewer, and a reason with none to nothing', () => {
    render(
      <MemoryRouter>
        <HighRiskFlag
          reasons={[
            reasonOf({ reason: 'WorkloadField', explanation: 'changes the image' }),
            reasonOf({ reason: 'Malformed', explanation: 'breaks the format' }),
            reasonOf({ reason: 'ReadRoleRule', explanation: 'adds a write rule' }),
            'The render failed.',
          ]}
        />
      </MemoryRouter>,
    );
    const links = screen.getAllByRole('link');
    expect(links).toHaveLength(1);
    expect(links[0]!.getAttribute('href')).toBe('/policy/WorkloadField');
    expect(screen.getByText(/changes the image/)).toBeTruthy();
    expect(screen.getByText(/breaks the format/)).toBeTruthy();
  });
});

describe('Forbidden', () => {
  it('UT26 names what is missing and gives a copyable kubectl auth can-i line', () => {
    render(<Forbidden error={new PermissionError('x', 'get', 'sreproposals.kaddie.org', 'kaddie-system')} />);
    expect(screen.getByRole('alert').textContent).toContain('You lack get on sreproposals.kaddie.org in kaddie-system');
    expect(screen.getByText('kubectl auth can-i get sreproposals.kaddie.org -n kaddie-system')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Copy command' }));
    expect(navigator.clipboard.writeText).toHaveBeenCalledWith('kubectl auth can-i get sreproposals.kaddie.org -n kaddie-system');
  });

  it('says cluster scope and leaves out -n when there is no namespace, and never suggests an RBAC change', () => {
    render(<Forbidden verb="get" resource="sreconfigs.kaddie.org" />);
    expect(screen.getByRole('alert').textContent).toContain('You lack get on sreconfigs.kaddie.org at cluster scope');
    expect(canIAsk({ verb: 'get', resource: 'sreconfigs.kaddie.org' })).toBe('kubectl auth can-i get sreconfigs.kaddie.org');
    expect(screen.getByRole('alert').textContent?.toLowerCase()).not.toMatch(/rolebinding|clusterrole|grant/);
  });

  it('quotes anything a shell would act on, so a copied line runs nothing else', () => {
    expect(shellQuote('pods/log')).toBe('pods/log');
    expect(shellQuote('x; rm -rf /')).toBe("'x; rm -rf /'");
    expect(shellQuote("it's")).toBe(`'it'\\''s'`);
    expect(canIAsk({ verb: 'get', resource: '$(id)', namespace: 'a b' })).toBe("kubectl auth can-i get '$(id)' -n 'a b'");
  });
});

describe('PermissionGate', () => {
  const check = { verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' };

  it('asks SelfSubjectAccessReview for the verb and resource, then enables the control', async () => {
    const { services, backend } = signedInServices();
    const onClick = vi.fn();
    renderWithServices(<GatedButton check={check} onClick={onClick}>Execute</GatedButton>, services);
    const button = screen.getByRole('button', { name: 'Execute' }) as HTMLButtonElement;
    expect(button.disabled).toBe(true);
    await waitFor(() => expect(button.disabled).toBe(false));
    expect(backend.callsTo('POST', SSAR_PATH)[0]?.body).toMatchObject({
      kind: 'SelfSubjectAccessReview',
      spec: { resourceAttributes: { verb: 'update', group: 'kaddie.org', resource: 'sreproposals', subresource: 'status', namespace: 'kaddie-system' } },
    });
    fireEvent.click(button);
    expect(onClick).toHaveBeenCalledTimes(1);
  });

  it('UT19 a denied control is disabled with the missing permission named, never hidden', async () => {
    const backend = defaultBackend().on('POST', SSAR_PATH, { status: { allowed: false } });
    const { services } = signedInServices(backend);
    const onClick = vi.fn();
    renderWithServices(<GatedButton check={check} onClick={onClick}>Dismiss</GatedButton>, services);
    const button = (await screen.findByRole('button', { name: 'Dismiss' })) as HTMLButtonElement;
    const reason = await screen.findByText(/Requires update on sreproposals.kaddie.org\/status in kaddie-system/);
    expect(button.disabled).toBe(true);
    expect(button.getAttribute('aria-describedby')).toBe(reason.closest('span.gate-reason')?.id);
    fireEvent.click(button);
    expect(onClick).not.toHaveBeenCalled();
  });

  it('a review that fails is treated as not allowed, with the reason', async () => {
    const backend = defaultBackend().on('POST', SSAR_PATH, apiError(502, 'UpstreamError', 'apiserver down'));
    const { services } = signedInServices(backend);
    renderWithServices(<GatedButton check={check} onClick={() => undefined}>Execute</GatedButton>, services);
    expect(await screen.findByText(/Couldn't confirm you may do this \(UpstreamError: apiserver down\)/)).toBeTruthy();
    expect((screen.getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(true);
  });

  it('a reason from elsewhere (execution paused) disables the control without asking', () => {
    const { services, backend } = signedInServices();
    renderWithServices(
      <PermissionGate check={check} blockedBy="execution is paused: maintenance">
        {(g) => (
          <button disabled={g.disabled} aria-describedby={g.describedBy}>
            Execute
          </button>
        )}
      </PermissionGate>,
      services,
    );
    expect((screen.getByRole('button', { name: 'Execute' }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText('execution is paused: maintenance')).toBeTruthy();
    expect(backend.callsTo('POST', SSAR_PATH)).toHaveLength(0);
  });
});

function Probe() {
  const { effective } = useSreMode();
  return <p data-testid="effective">{effective}</p>;
}

function renderMode(backend: ReturnType<typeof defaultBackend>) {
  const { services } = signedInServices(backend);
  return renderWithServices(
    <ModeProvider>
      <ModeBanner />
      <Probe />
    </ModeProvider>,
    services,
  );
}

describe('ModeBanner', () => {
  it('shows nothing while Enabled', async () => {
    renderMode(defaultBackend());
    await waitFor(() => expect(screen.getByTestId('effective').textContent).toBe('Enabled'));
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('UT19 shows the mode, reason and changedBy for ExecutionPaused and for Halted', async () => {
    renderMode(defaultBackend().on('GET', SRECONFIG_PATH, sreConfig('ExecutionPaused', { reason: 'maintenance window', changedBy: 'bob' })));
    expect((await screen.findByRole('status')).textContent).toContain('Execution paused: maintenance window (changed by bob)');
    expect(screen.getByTestId('effective').textContent).toBe('ExecutionPaused');
  });

  it('UT19 a missing SREConfig is Halted and shows the installer hint', async () => {
    renderMode(defaultBackend().on('GET', SRECONFIG_PATH, kubeNotFound('sreconfigs.kaddie.org "default"')));
    const banner = await screen.findByText(/SREConfig\/default does not exist/);
    expect(banner.closest('.banner')?.textContent).toContain('kubectl apply -f -');
    expect(screen.getByTestId('effective').textContent).toBe('Halted');
  });

  it('UT19 an SREConfig the viewer cannot read counts as Halted and names the missing permission', async () => {
    renderMode(defaultBackend().on('GET', SRECONFIG_PATH, kubeForbidden('get', 'sreconfigs', 'kaddie.org')));
    const banner = await screen.findByText(/can't be confirmed/);
    const region = within(banner.closest('.banner') as HTMLElement);
    expect(region.getByText(/You lack get on sreconfigs.kaddie.org at cluster scope/)).toBeTruthy();
    expect(screen.getByTestId('effective').textContent).toBe('Halted');
  });

  it('says when triggers are paused', async () => {
    renderMode(defaultBackend().on('GET', SRECONFIG_PATH, sreConfig('Enabled', { triggersPaused: true })));
    expect((await screen.findByRole('status')).textContent).toContain('Triggers are paused');
  });
});

describe('CopyLink', () => {
  it('UT26 copies origin plus a route of identifiers and filters, with no token', async () => {
    render(
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <CopyLink to={routes.session('ses_1', { seq: 12 })} />
        <CopyLink to={routes.sessions({ source: 'Trigger', namespace: 'prod' })} label="Copy filter link" />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getAllByRole('button', { name: 'Copy link' })[0] as HTMLElement);
    await waitFor(() => expect(navigator.clipboard.writeText).toHaveBeenCalled());
    fireEvent.click(screen.getByRole('button', { name: 'Copy filter link' }));
    const copied = vi.mocked(navigator.clipboard.writeText).mock.calls.map((c) => c[0]);
    expect(copied).toEqual([`${window.location.origin}/sessions/ses_1?seq=12`, `${window.location.origin}/sessions?source=Trigger&namespace=prod`]);
    for (const url of copied) expect(url).not.toMatch(/token|bearer|eyJ|kube-token/i);
  });

  it('falls back to a selected field when the clipboard is refused', async () => {
    vi.mocked(navigator.clipboard.writeText).mockRejectedValueOnce(new Error('denied'));
    render(
      <MemoryRouter future={{ v7_startTransition: true, v7_relativeSplatPath: true }}>
        <CopyLink to={routes.system()} />
      </MemoryRouter>,
    );
    fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
    const field = (await screen.findByLabelText('Copy link: select and copy')) as HTMLInputElement;
    expect(field.value).toBe(`${window.location.origin}/system`);
  });
});

describe('services', () => {
  it('ServicesProvider is required', () => {
    expect(() => render(<GatedButton check={{ verb: 'get', resource: 'x' }} onClick={() => undefined}>x</GatedButton>)).toThrow(/ServicesProvider/);
  });
});
