import { useEffect } from 'react';

export function RecurrenceView() {
  useEffect(() => {
    document.title = 'Recurrence view · Kaddie';
  }, []);
  return (
    <div className="view">
      <h1>Recurrence view</h1>
    </div>
  );
}
