import { useEffect } from 'react';

export function TimelineView() {
  useEffect(() => {
    document.title = 'Agent change timeline · Kaddie';
  }, []);
  return (
    <div className="view">
      <h1>Agent change timeline</h1>
    </div>
  );
}
