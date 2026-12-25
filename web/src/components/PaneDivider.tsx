export function PaneDivider({ side }: { side: 'left' | 'right' }) {
  const property = '--' + side + '-width';
  const resize = (node: HTMLButtonElement, x: number) => {
    const w = side === 'left' ? x - 62 : window.innerWidth - x;
    const max = side === 'left' ? Math.min(370, window.innerWidth * 0.25) : window.innerWidth * 0.42;
    const min = side === 'left' ? 225 : 355;
    node.parentElement?.style.setProperty(property, Math.round(Math.max(min, Math.min(max, w))) + 'px');
  };
  return (
    <button
      className="divider"
      aria-label={side === 'left' ? '调整任务栏宽度' : '调整审批栏宽度'}
      title="拖动调整宽度，双击复位"
      onPointerDown={(e) => e.currentTarget.setPointerCapture(e.pointerId)}
      onPointerMove={(e) => {
        if (e.currentTarget.hasPointerCapture(e.pointerId)) resize(e.currentTarget, e.clientX);
      }}
      onDoubleClick={(e) => e.currentTarget.parentElement?.style.removeProperty(property)}
      onKeyDown={(e) => {
        if (e.key === 'ArrowLeft' || e.key === 'ArrowRight')
          resize(
            e.currentTarget,
            e.currentTarget.getBoundingClientRect().left + (e.key === 'ArrowLeft' ? -16 : 16),
          );
      }}
    />
  );
}
