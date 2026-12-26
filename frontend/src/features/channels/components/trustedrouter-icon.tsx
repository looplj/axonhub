// 职责: 渲染 TrustedRouter 图标。
// 关联文件:
//   frontend/src/features/channels/data/config_channels.ts
//   frontend/src/features/channels/data/config_providers.ts
import React from 'react';

interface TrustedRouterIconProps {
  size?: number | string;
  className?: string;
  style?: React.CSSProperties;
}

export const TrustedRouterIcon: React.FC<TrustedRouterIconProps> = ({
  size = 20,
  className = '',
  style = {},
  ...rest
}) => {
  return (
    <svg
      height={size}
      style={{ flex: '0 0 auto', lineHeight: 1, ...style }}
      viewBox='0 0 64 64'
      width={size}
      xmlns='http://www.w3.org/2000/svg'
      className={className}
      {...rest}
    >
      <title>TrustedRouter</title>
      <rect width='64' height='64' rx='15' fill='#0a0e0b' />
      <g transform='translate(4,4) scale(2.3333)' fill='none' strokeLinecap='round' strokeLinejoin='round'>
        <path d='M1.4 7.5 H6.5 L11 12 M1.4 16.5 H4 L8.5 12 M1.4 12 H15.5' stroke='#ede8db' strokeWidth='2' />
        <circle cx='15.5' cy='12' r='1.9' fill='#a9cdb9' stroke='none' />
        <path d='M17.4 12 H22.6' stroke='#a9cdb9' strokeWidth='2' />
      </g>
    </svg>
  );
};
