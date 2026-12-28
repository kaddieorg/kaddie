/* The Cluster page. The one React component of the page: it gathers the state, hands it to the engine
   (engine/engine.ts), which owns everything inside #mapview, and says what a press there does to the rest of
   the app. */
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useLocation, useNavigate, useNavigationType } from 'react-router-dom';

import { useFeedActions } from '../feed/actions';
import { useFeedMarks } from '../feed/cluster';
import { OBJECT_PARAM, parseObjectKey, type ObjectKey } from '../routes';
import { useServices } from '../services';
import { useNamespaces } from '../shell/useNamespaces';
import { useResource } from '../state/resource';
import { useStore } from '../state/store';
import { isNarrow } from '../state/ui';
import { ClusterStates } from './ClusterStates';
import type { Host } from './engine/engine';
import { Reader, type Reading } from './reader/Reader';
import { rolloutsOf } from './rollouts';
import { tileTitle } from './stacks';
import type { KindId } from './types';
import { useCluster } from './useCluster';

export function ClusterPage() {
  const { clusterPage, data, feed, ui } = useServices();
  const main = useRef<HTMLElement>(null);
  const engine = clusterPage.engine();
  const { read, store } = useCluster();
  const { ns, setNs } = useNamespaces();
  const { byObject, picked, follow } = useFeedMarks();
  const { showChange, investigate, clearPick, explain } = useFeedActions();
  const [reading, setReading] = useState<Reading | null>(null);
  const turn = useRef(0);
  const pick = useStore(feed.ui, (s) => s.pick);
  const proposals = useResource(data.proposals);
  const location = useLocation();
  const navigate = useNavigate();
  const navigation = useNavigationType();

  const snapshot = read.value ?? null;
  const rollouts = useMemo(
    () => (snapshot && proposals.value ? rolloutsOf(proposals.value, snapshot.model) : new Map()),
    [snapshot, proposals.value],
  );

  /* The engine lives longer than one render of the page, so it calls through to the newest of these. */
  const address = useRef(location);
  address.current = location;
  const latest = useRef<Host>(null!);
  latest.current = {
    openCard: (key) => void store.openCard(key),
    follow,
    openChange: showChange,
    ask: (about) => investigate(tileTitle(about)),
    focused: (object) => {
      const params = new URLSearchParams(address.current.search);
      if (object) params.set(OBJECT_PARAM, object);
      else params.delete(OBJECT_PARAM);
      const search = params.size ? `?${params}` : '';
      if (search !== address.current.search) navigate({ pathname: address.current.pathname, search }, { replace: true });
    },
    showAllNamespaces: () => setNs([]),
    clearPick,
    read: (what, object) => setReading({ what, object, turn: ++turn.current }),
    retry: (kinds) => void (kinds === 'all' ? read.refresh() : store.retry(...(kinds.split(' ') as KindId[]))),
    drawerOver: () => ui.get().drawer !== null && isNarrow(),
  };

  useLayoutEffect(
    () =>
      engine.attach(main.current!, {
        openCard: (key) => latest.current.openCard(key),
        follow: (mark) => latest.current.follow(mark),
        openChange: (session, change) => latest.current.openChange(session, change),
        ask: (about) => latest.current.ask(about),
        focused: (object) => latest.current.focused(object),
        showAllNamespaces: () => latest.current.showAllNamespaces(),
        clearPick: () => latest.current.clearPick(),
        read: (what, object) => latest.current.read(what, object),
        retry: (kinds) => latest.current.retry(kinds),
        drawerOver: () => latest.current.drawerOver(),
      }),
    [engine],
  );

  useEffect(() => engine.update({ snapshot, namespaces: ns, fed: byObject, aimed: picked, pick, rollouts }), [engine, snapshot, ns, byObject, picked, pick, rollouts]);

  /* ?object= names the object in view, so a view can be bookmarked and a link elsewhere can lead to it. */
  const named = new URLSearchParams(location.search).get(OBJECT_PARAM);
  const object = named && parseObjectKey(named) ? (named as ObjectKey) : null;
  useEffect(() => {
    /* On a narrow screen the drawer lies over the page a link leads to. */
    if (navigation === 'PUSH' && object && isNarrow()) ui.set((s) => ({ ...s, drawer: null }));
    /* The find box asks for the ring with the address it goes to. Back and Forward do not ring again. */
    const ring = navigation !== 'POP' && (location.state as { ring?: boolean } | null)?.ring === true;
    engine.address(object, navigation === 'POP', ring);
  }, [engine, ui, object, navigation, location.key, location.state]);

  return (
    <>
      <main id="mapview" ref={main}>
        <ClusterStates read={read} store={store} picked={ns} onShowAll={() => setNs([])} />
      </main>
      <Reader
        reading={reading}
        model={snapshot?.model ?? null}
        onClose={() => setReading(null)}
        onAsk={(message) => {
          setReading(null);
          explain(message);
        }}
      />
    </>
  );
}
