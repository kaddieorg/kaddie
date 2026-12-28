/* The Feed card a question was asked from, kept above the conversation. Its label and headline were copied in the
   browser when you asked. Nothing is sent to Kaddie but the message you type. */
import { Text } from '../components/Text/Text';
import { useServices } from '../services';
import { useStore } from '../state/store';
import { Icon } from '../ui/Icon';
import { useFeedActions } from './actions';
import { useFeed } from './useFeed';
import type { Pin } from './memory';

export function FeedPin() {
  const { feed: memory } = useServices();
  const pin = useStore(memory.ui, (s) => s.pin);
  return pin ? <PinButton pin={pin} /> : null;
}

function PinButton({ pin }: { pin: Pin }) {
  const { items } = useFeed();
  const actions = useFeedActions();
  return (
    <button
      type="button"
      className={`pin ${pin.tone}`}
      data-do={`feed:${pin.key}`}
      title="Back to this card in the Feed"
      onClick={() => actions.showCard(items.find((i) => i.key === pin.key), pin.key)}
    >
      <span className="strip">
        <Icon name={pin.icon} />
        <b>{pin.label}</b>
        <em>Back to the card</em>
      </span>
      <span className="ph">
        <Text value={pin.head} />
      </span>
    </button>
  );
}
