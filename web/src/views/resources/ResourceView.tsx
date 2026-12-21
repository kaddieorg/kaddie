import { useEffect } from 'react';

export function ResourceView() {
  useEffect(() => {
    document.title = 'Resource view · Kaddie';
  }, []);
  return (
    <div className="view">
      <h1>Resource view</h1>
    </div>
  );
}
